package ha

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// ElectorConfig configures the HA leader elector.
type ElectorConfig struct {
	Peer              string
	Bind              string
	Secret            string
	Priority          int
	HeartbeatInterval time.Duration
	FailoverTimeout   time.Duration
	StateHashFunc     func() uint64
	OnPromote         func()
	OnDemote          func()
}

// ElectorStatus represents a snapshot of the HA elector runtime state.
type ElectorStatus struct {
	Enabled           bool
	Role              Role
	Priority          int
	Bind              string
	Peer              string
	HeartbeatInterval time.Duration
	FailoverTimeout   time.Duration
	LastPeerHeartbeat time.Time
	PeerRole          Role
	PeerPriority      int
	PeerStateHash     uint64
	LocalStateHash    uint64
	StateSynced       bool
	PeerActive        bool
}

// Elector manages the active-standby election state machine and heartbeat transport.
type Elector struct {
	cfg ElectorConfig

	role atomic.Uint32 // stores Role

	mu                  sync.Mutex
	lastLeaderHeartbeat time.Time
	lastPeerHeartbeat   time.Time
	peerRole            Role
	peerPriority        int
	peerStateHash       uint64
	conn                *net.UDPConn
	peerAddr            *net.UDPAddr
	closeOnce           sync.Once
	closed              atomic.Bool
}

// NewElector constructs an Elector with default fallback values.
func NewElector(cfg ElectorConfig) *Elector {
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = 2 * time.Second
	}
	if cfg.FailoverTimeout <= 0 {
		cfg.FailoverTimeout = 6 * time.Second
	}
	if cfg.Bind == "" {
		cfg.Bind = ":7400"
	}

	e := &Elector{
		cfg: cfg,
	}
	e.role.Store(uint32(RoleStandby))
	return e
}

// Role returns the current cluster role atomically.
func (e *Elector) Role() Role {
	r := e.role.Load()
	if r > 255 {
		return RoleUnknown
	}
	return Role(r)
}

// IsLeader reports whether the current node is the active leader.
func (e *Elector) IsLeader() bool {
	return e.Role() == RoleLeader
}

// Status returns a point-in-time snapshot of the HA elector state.
func (e *Elector) Status() ElectorStatus {
	if e == nil {
		return ElectorStatus{}
	}

	var localHash uint64
	if e.cfg.StateHashFunc != nil {
		localHash = e.cfg.StateHashFunc()
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	peerActive := !e.lastPeerHeartbeat.IsZero() && time.Since(e.lastPeerHeartbeat) <= e.cfg.FailoverTimeout
	stateSynced := peerActive && e.peerStateHash != 0 && localHash == e.peerStateHash

	return ElectorStatus{
		Enabled:           true,
		Role:              e.Role(),
		Priority:          e.cfg.Priority,
		Bind:              e.cfg.Bind,
		Peer:              e.cfg.Peer,
		HeartbeatInterval: e.cfg.HeartbeatInterval,
		FailoverTimeout:   e.cfg.FailoverTimeout,
		LastPeerHeartbeat: e.lastPeerHeartbeat,
		PeerRole:          e.peerRole,
		PeerPriority:      e.peerPriority,
		PeerStateHash:     e.peerStateHash,
		LocalStateHash:    localHash,
		StateSynced:       stateSynced,
		PeerActive:        peerActive,
	}
}

func (e *Elector) isWinner(peerPriority int, peerAddr string) bool {
	if e.cfg.Priority != peerPriority {
		return e.cfg.Priority < peerPriority
	}
	if e.cfg.Bind != "" && e.cfg.Peer != "" && e.cfg.Bind != e.cfg.Peer {
		return e.cfg.Bind < e.cfg.Peer
	}
	if e.cfg.Bind != "" && peerAddr != "" && e.cfg.Bind != peerAddr {
		return e.cfg.Bind < peerAddr
	}
	return false
}

func (e *Elector) transitionTo(newRole Role) {
	e.mu.Lock()
	r := e.role.Load()
	var current Role
	if r <= 255 {
		current = Role(r)
	}
	if current == newRole {
		e.mu.Unlock()
		return
	}
	e.role.Store(uint32(newRole))
	e.mu.Unlock()

	slog.Info("HA role transition", "from", current.String(), "to", newRole.String())
	switch newRole {
	case RoleLeader:
		if e.cfg.OnPromote != nil {
			e.cfg.OnPromote()
		}
	case RoleStandby:
		if e.cfg.OnDemote != nil {
			e.cfg.OnDemote()
		}
	}
}

func (e *Elector) sendHeartbeat() error {
	e.mu.Lock()
	conn := e.conn
	peerAddr := e.peerAddr
	e.mu.Unlock()

	if conn == nil || peerAddr == nil {
		return nil
	}

	var stateHash uint64
	if e.cfg.StateHashFunc != nil {
		stateHash = e.cfg.StateHashFunc()
	}

	p := e.cfg.Priority
	if p < -1<<31 {
		p = -1 << 31
	} else if p > 1<<31-1 {
		p = 1<<31 - 1
	}

	frame := HeartbeatFrame{
		Magic:     [4]byte{'E', 'T', 'H', 'D'},
		EpochNs:   uint64(time.Now().UnixNano()),
		Role:      e.Role(),
		Priority:  int32(p),
		StateHash: stateHash,
	}

	data := frame.Encode(e.cfg.Secret)
	_, err := conn.WriteToUDP(data, peerAddr)
	return err
}

func (e *Elector) checkFailover() {
	if e.Role() == RoleLeader {
		return
	}

	e.mu.Lock()
	elapsed := time.Since(e.lastLeaderHeartbeat)
	timedOut := elapsed >= e.cfg.FailoverTimeout
	e.mu.Unlock()

	if timedOut {
		slog.Warn("HA leader heartbeat timeout, promoting to leader",
			"elapsed", elapsed, "timeout", e.cfg.FailoverTimeout)
		e.transitionTo(RoleLeader)
	}
}

func (e *Elector) handleIncomingHeartbeat(data []byte, fromAddr string) {
	frame, err := DecodeHeartbeatFrame(data, e.cfg.Secret)
	if err != nil {
		slog.Debug("HA invalid heartbeat frame ignored", "error", err)
		return
	}

	now := time.Now()
	e.mu.Lock()
	e.lastPeerHeartbeat = now
	e.peerRole = frame.Role
	e.peerPriority = int(frame.Priority)
	e.peerStateHash = frame.StateHash
	if frame.Role == RoleLeader {
		e.lastLeaderHeartbeat = now
	}
	e.mu.Unlock()

	currentRole := e.Role()
	peerRole := frame.Role

	if peerRole == RoleLeader {
		if currentRole == RoleLeader {
			// Split-brain: both claim leader
			if !e.isWinner(int(frame.Priority), fromAddr) {
				slog.Warn("Split-brain detected: peer has higher election priority, self-demoting to standby",
					"my_priority", e.cfg.Priority, "peer_priority", frame.Priority)
				e.transitionTo(RoleStandby)
				return
			}
			return
		}

		// Peer is active leader, stay standby
		if e.cfg.StateHashFunc != nil && frame.StateHash != 0 {
			myHash := e.cfg.StateHashFunc()
			if myHash != 0 && myHash != frame.StateHash {
				slog.Debug("HA state hash divergence detected",
					"peer_hash", frame.StateHash, "my_hash", myHash)
			}
		}
		return
	}

	if peerRole == RoleStandby {
		if currentRole == RoleStandby {
			// Both are standby: election tiebreak
			if e.isWinner(int(frame.Priority), fromAddr) {
				slog.Info("Startup election: winning tiebreaker, promoting to leader",
					"my_priority", e.cfg.Priority, "peer_priority", frame.Priority)
				e.transitionTo(RoleLeader)
			}
		}
	}
}

// Close terminates the UDP connection and marks the elector closed.
func (e *Elector) Close() error {
	var err error
	e.closeOnce.Do(func() {
		e.closed.Store(true)
		e.mu.Lock()
		if e.conn != nil {
			err = e.conn.Close()
		}
		e.mu.Unlock()
	})
	return err
}

// Run starts the election lifecycle, sending and monitoring heartbeats.
func (e *Elector) Run(ctx context.Context) error {
	laddr, err := net.ResolveUDPAddr("udp", e.cfg.Bind)
	if err != nil {
		return fmt.Errorf("resolve ha bind addr %s: %w", e.cfg.Bind, err)
	}
	raddr, err := net.ResolveUDPAddr("udp", e.cfg.Peer)
	if err != nil {
		return fmt.Errorf("resolve ha peer addr %s: %w", e.cfg.Peer, err)
	}

	conn, err := net.ListenUDP("udp", laddr)
	if err != nil {
		return fmt.Errorf("listen ha udp %s: %w", e.cfg.Bind, err)
	}

	e.mu.Lock()
	e.conn = conn
	e.peerAddr = raddr
	e.lastLeaderHeartbeat = time.Now()
	e.mu.Unlock()

	defer func() {
		_ = e.Close()
		e.transitionTo(RoleStandby)
	}()

	go func() {
		<-ctx.Done()
		_ = e.Close()
	}()

	slog.Info("HA elector started", "bind", e.cfg.Bind, "peer", e.cfg.Peer, "priority", e.cfg.Priority)

	// Send initial hello
	_ = e.sendHeartbeat()

	var wg sync.WaitGroup

	// Heartbeat sender loop
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(e.cfg.HeartbeatInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := e.sendHeartbeat(); err != nil && ctx.Err() == nil && !e.closed.Load() {
					slog.Debug("Failed to send HA heartbeat", "error", err)
				}
			}
		}
	}()

	// Failover monitor loop
	wg.Add(1)
	go func() {
		defer wg.Done()
		checkInterval := e.cfg.HeartbeatInterval / 2
		if checkInterval <= 0 {
			checkInterval = 50 * time.Millisecond
		}
		ticker := time.NewTicker(checkInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				e.checkFailover()
			}
		}
	}()

	// Heartbeat receiver loop
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 512)
		for {
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ctx.Err() != nil || e.closed.Load() {
					return
				}
				slog.Debug("HA UDP read error", "error", err)
				return
			}
			e.handleIncomingHeartbeat(buf[:n], from.String())
		}
	}()

	wg.Wait()
	return nil
}
