package ha

import (
	"context"
	"crypto/hmac"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeartbeatEncodeDecodeRoundtrip(t *testing.T) {
	secret := "test-cluster-secret"

	t.Run("v2 frame with priority", func(t *testing.T) {
		orig := HeartbeatFrame{
			Magic:     [4]byte{'E', 'T', 'H', 'D'},
			EpochNs:   uint64(time.Now().UnixNano()),
			Role:      RoleLeader,
			Priority:  42,
			StateHash: 0xDEADBEEFCAFE,
		}

		encoded := orig.Encode(secret)
		if len(encoded) != FrameSizeV2 {
			t.Fatalf("expected encoded length %d, got %d", FrameSizeV2, len(encoded))
		}

		decoded, err := DecodeHeartbeatFrame(encoded, secret)
		if err != nil {
			t.Fatalf("unexpected decode error: %v", err)
		}

		if decoded.Magic != orig.Magic {
			t.Errorf("magic mismatch: expected %v, got %v", orig.Magic, decoded.Magic)
		}
		if decoded.EpochNs != orig.EpochNs {
			t.Errorf("epoch mismatch: expected %d, got %d", orig.EpochNs, decoded.EpochNs)
		}
		if decoded.Role != orig.Role {
			t.Errorf("role mismatch: expected %v, got %v", orig.Role, decoded.Role)
		}
		if decoded.Priority != orig.Priority {
			t.Errorf("priority mismatch: expected %d, got %d", orig.Priority, decoded.Priority)
		}
		if decoded.StateHash != orig.StateHash {
			t.Errorf("state hash mismatch: expected %d, got %d", orig.StateHash, decoded.StateHash)
		}
		if !hmac.Equal(decoded.ClusterToken[:], orig.ClusterToken[:]) {
			t.Errorf("token mismatch")
		}
	})

	t.Run("v1 frame legacy 37 bytes", func(t *testing.T) {
		orig := HeartbeatFrame{
			Magic:     [4]byte{'E', 'T', 'H', 'D'},
			EpochNs:   1234567890,
			Role:      RoleStandby,
			StateHash: 987654321,
		}

		encoded := orig.EncodeV1(secret)
		if len(encoded) != FrameSizeV1 {
			t.Fatalf("expected encoded length %d, got %d", FrameSizeV1, len(encoded))
		}

		decoded, err := DecodeHeartbeatFrame(encoded, secret)
		if err != nil {
			t.Fatalf("unexpected decode error: %v", err)
		}

		if decoded.Role != RoleStandby {
			t.Errorf("expected role standby, got %v", decoded.Role)
		}
		if decoded.Priority != 0 {
			t.Errorf("expected default priority 0 for v1 frame, got %d", decoded.Priority)
		}
		if decoded.StateHash != 987654321 {
			t.Errorf("expected state hash 987654321, got %d", decoded.StateHash)
		}
	})

	t.Run("invalid frame sizes", func(t *testing.T) {
		_, err := DecodeHeartbeatFrame([]byte("too short"), secret)
		if !errors.Is(err, ErrInvalidFrameSize) {
			t.Errorf("expected ErrInvalidFrameSize, got %v", err)
		}
	})

	t.Run("invalid magic", func(t *testing.T) {
		bad := make([]byte, FrameSizeV2)
		copy(bad[:4], []byte("XXXX"))
		_, err := DecodeHeartbeatFrame(bad, secret)
		if !errors.Is(err, ErrInvalidMagic) {
			t.Errorf("expected ErrInvalidMagic, got %v", err)
		}
	})
}

func TestHMACRejection(t *testing.T) {
	secretA := "secret-alpha"
	secretB := "secret-bravo"

	frame := HeartbeatFrame{
		Magic:     [4]byte{'E', 'T', 'H', 'D'},
		EpochNs:   uint64(time.Now().UnixNano()),
		Role:      RoleLeader,
		Priority:  0,
		StateHash: 12345,
	}

	encoded := frame.Encode(secretA)

	// Decoding with different secret must fail with ErrInvalidToken
	_, err := DecodeHeartbeatFrame(encoded, secretB)
	if !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken, got %v", err)
	}
}

func getFreePort(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("get free udp port: %v", err)
	}
	addr := l.LocalAddr().String()
	_ = l.Close()
	return addr
}

func TestElectionTiebreak(t *testing.T) {
	addrA := getFreePort(t)
	addrB := getFreePort(t)
	secret := "tiebreak-secret"

	var promotedA, promotedB atomic.Bool

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Instance A has priority 0 (lower wins)
	electorA := NewElector(ElectorConfig{
		Bind:              addrA,
		Peer:              addrB,
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 30 * time.Millisecond,
		FailoverTimeout:   200 * time.Millisecond,
		OnPromote: func() {
			promotedA.Store(true)
		},
	})

	// Instance B has priority 1
	electorB := NewElector(ElectorConfig{
		Bind:              addrB,
		Peer:              addrA,
		Secret:            secret,
		Priority:          1,
		HeartbeatInterval: 30 * time.Millisecond,
		FailoverTimeout:   200 * time.Millisecond,
		OnPromote: func() {
			promotedB.Store(true)
		},
	})

	errChA := make(chan error, 1)
	errChB := make(chan error, 1)

	go func() { errChA <- electorA.Run(ctx) }()
	go func() { errChB <- electorB.Run(ctx) }()

	// Wait for election result
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if electorA.IsLeader() && !electorB.IsLeader() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if !electorA.IsLeader() {
		t.Errorf("expected elector A (priority 0) to be leader, got role %s", electorA.Role())
	}
	if electorB.IsLeader() {
		t.Errorf("expected elector B (priority 1) to be standby, got role %s", electorB.Role())
	}
	if !promotedA.Load() {
		t.Errorf("expected OnPromote to be called on elector A")
	}
	if promotedB.Load() {
		t.Errorf("expected OnPromote NOT to be called on elector B")
	}
}

func TestFailoverOnSilence(t *testing.T) {
	addrA := getFreePort(t)
	addrB := getFreePort(t)
	secret := "failover-secret"

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var promotedB atomic.Bool

	// Leader A
	electorA := NewElector(ElectorConfig{
		Bind:              addrA,
		Peer:              addrB,
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   100 * time.Millisecond,
	})

	// Standby B
	electorB := NewElector(ElectorConfig{
		Bind:              addrB,
		Peer:              addrA,
		Secret:            secret,
		Priority:          1,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   100 * time.Millisecond,
		OnPromote: func() {
			promotedB.Store(true)
		},
	})

	ctxA, cancelA := context.WithCancel(ctx)
	go func() { _ = electorA.Run(ctxA) }()
	go func() { _ = electorB.Run(ctx) }()

	// Wait until A is leader
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if electorA.IsLeader() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if !electorA.IsLeader() {
		t.Fatalf("expected elector A to establish initial leadership")
	}

	// Stop leader A
	cancelA()
	stopTime := time.Now()

	// Standby B should promote within failoverTimeout + 1 heartbeat
	for time.Now().Before(deadline) {
		if electorB.IsLeader() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	elapsed := time.Since(stopTime)
	if !electorB.IsLeader() {
		t.Fatalf("expected elector B to promote to leader after silence, current role: %s", electorB.Role())
	}
	if !promotedB.Load() {
		t.Errorf("expected OnPromote to be invoked on elector B")
	}
	t.Logf("elector B promoted in %v (timeout was 100ms)", elapsed)
}

func TestDemoteOnPeerLeader(t *testing.T) {
	addrA := getFreePort(t)
	addrB := getFreePort(t)
	secret := "demote-secret"

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Running leader A (priority 1)
	electorA := NewElector(ElectorConfig{
		Bind:              addrA,
		Peer:              addrB,
		Secret:            secret,
		Priority:          1,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   150 * time.Millisecond,
	})

	// Run A first so it becomes leader alone
	go func() { _ = electorA.Run(ctx) }()

	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if electorA.IsLeader() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !electorA.IsLeader() {
		t.Fatalf("elector A did not become leader")
	}

	// Now node B (priority 0) starts. Even with lower priority number,
	// because A is already leading, B should observe leader heartbeats and enter Standby.
	electorB := NewElector(ElectorConfig{
		Bind:              addrB,
		Peer:              addrA,
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   150 * time.Millisecond,
	})

	go func() { _ = electorB.Run(ctx) }()

	time.Sleep(100 * time.Millisecond)

	if electorB.IsLeader() {
		t.Errorf("expected recovering node B to remain in standby, but it took leader role")
	}
	if !electorA.IsLeader() {
		t.Errorf("expected running leader A to maintain leadership")
	}
}

func TestSplitBrainConvergence(t *testing.T) {
	addrA := getFreePort(t)
	addrB := getFreePort(t)
	secret := "splitbrain-secret"

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var demotedB atomic.Bool

	// Node A: priority 0
	electorA := NewElector(ElectorConfig{
		Bind:              addrA,
		Peer:              addrB,
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   150 * time.Millisecond,
	})

	// Node B: priority 1
	electorB := NewElector(ElectorConfig{
		Bind:              addrB,
		Peer:              addrA,
		Secret:            secret,
		Priority:          1,
		HeartbeatInterval: 25 * time.Millisecond,
		FailoverTimeout:   150 * time.Millisecond,
		OnDemote: func() {
			demotedB.Store(true)
		},
	})

	// Force both to be leaders to simulate split-brain
	electorA.ForceRole(RoleLeader)
	electorB.ForceRole(RoleLeader)

	go func() { _ = electorA.Run(ctx) }()
	go func() { _ = electorB.Run(ctx) }()

	// Once network heartbeats flow, B should self-demote because A has priority 0 < 1
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		if electorA.IsLeader() && !electorB.IsLeader() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !electorA.IsLeader() {
		t.Errorf("expected node A (priority 0) to remain leader")
	}
	if electorB.IsLeader() {
		t.Errorf("expected node B (priority 1) to self-demote to standby")
	}
	if !demotedB.Load() {
		t.Errorf("expected OnDemote to be called on node B")
	}
}

func TestElector_Status(t *testing.T) {
	t.Run("nil elector returns disabled status", func(t *testing.T) {
		var nilElector *Elector
		st := nilElector.Status()
		if st.Enabled {
			t.Errorf("expected Enabled false for nil elector, got true")
		}
	})

	t.Run("initial state before peer connection", func(t *testing.T) {
		e := NewElector(ElectorConfig{
			Peer:              "127.0.0.1:7401",
			Bind:              ":7400",
			Priority:          0,
			HeartbeatInterval: 1 * time.Second,
			FailoverTimeout:   3 * time.Second,
			StateHashFunc: func() uint64 {
				return 0x1111222233334444
			},
		})

		st := e.Status()
		if !st.Enabled {
			t.Errorf("expected Enabled true")
		}
		if st.Role != RoleStandby {
			t.Errorf("expected Role Standby, got %v", st.Role)
		}
		if st.Priority != 0 {
			t.Errorf("expected Priority 0, got %d", st.Priority)
		}
		if st.Peer != "127.0.0.1:7401" {
			t.Errorf("expected Peer 127.0.0.1:7401, got %s", st.Peer)
		}
		if !st.LastPeerHeartbeat.IsZero() {
			t.Errorf("expected zero LastPeerHeartbeat initially")
		}
		if st.PeerActive {
			t.Errorf("expected PeerActive false initially")
		}
		if st.StateSynced {
			t.Errorf("expected StateSynced false initially")
		}
		if st.LocalStateHash != 0x1111222233334444 {
			t.Errorf("expected LocalStateHash 0x1111222233334444, got 0x%x", st.LocalStateHash)
		}
	})

	t.Run("updates after receiving peer heartbeat", func(t *testing.T) {
		secret := "status-test-secret"
		localHash := uint64(0xABCDEF0123456789)
		e := NewElector(ElectorConfig{
			Peer:            "127.0.0.1:7401",
			Bind:            ":7400",
			Secret:          secret,
			Priority:        0,
			FailoverTimeout: 2 * time.Second,
			StateHashFunc: func() uint64 {
				return localHash
			},
		})

		// Send standby heartbeat matching local hash
		frame := HeartbeatFrame{
			Magic:     [4]byte{'E', 'T', 'H', 'D'},
			EpochNs:   uint64(time.Now().UnixNano()),
			Role:      RoleStandby,
			Priority:  1,
			StateHash: 0xABCDEF0123456789,
		}
		data := frame.Encode(secret)
		e.handleIncomingHeartbeat(data, "127.0.0.1:7401")

		st := e.Status()
		if st.LastPeerHeartbeat.IsZero() {
			t.Errorf("expected LastPeerHeartbeat to be recorded")
		}
		if !st.PeerActive {
			t.Errorf("expected PeerActive true after heartbeat")
		}
		if st.PeerRole != RoleStandby {
			t.Errorf("expected PeerRole Standby, got %v", st.PeerRole)
		}
		if st.PeerPriority != 1 {
			t.Errorf("expected PeerPriority 1, got %d", st.PeerPriority)
		}
		if st.PeerStateHash != 0xABCDEF0123456789 {
			t.Errorf("expected PeerStateHash 0xABCDEF0123456789, got 0x%x", st.PeerStateHash)
		}
		if !st.StateSynced {
			t.Errorf("expected StateSynced true when hashes match")
		}

		// Now send heartbeat with diverging state hash
		frame.StateHash = 0x9999999999999999
		dataDiverged := frame.Encode(secret)
		e.handleIncomingHeartbeat(dataDiverged, "127.0.0.1:7401")

		stDiverged := e.Status()
		if stDiverged.StateSynced {
			t.Errorf("expected StateSynced false when hashes diverge")
		}
		if stDiverged.PeerStateHash != 0x9999999999999999 {
			t.Errorf("expected PeerStateHash 0x9999999999999999, got 0x%x", stDiverged.PeerStateHash)
		}
	})

	t.Run("peer becomes inactive after failover timeout silence", func(t *testing.T) {
		secret := "silence-secret"
		e := NewElector(ElectorConfig{
			Peer:            "127.0.0.1:7401",
			Bind:            ":7400",
			Secret:          secret,
			Priority:        0,
			FailoverTimeout: 100 * time.Millisecond,
		})

		frame := HeartbeatFrame{
			Magic:     [4]byte{'E', 'T', 'H', 'D'},
			EpochNs:   uint64(time.Now().UnixNano()),
			Role:      RoleStandby,
			Priority:  1,
			StateHash: 0x1234,
		}
		data := frame.Encode(secret)
		e.handleIncomingHeartbeat(data, "127.0.0.1:7401")

		st := e.Status()
		if !st.PeerActive {
			t.Fatalf("expected PeerActive true initially")
		}

		// Wait for timeout to elapse
		time.Sleep(150 * time.Millisecond)

		stExpired := e.Status()
		if stExpired.PeerActive {
			t.Errorf("expected PeerActive false after silence exceeding FailoverTimeout")
		}
		if stExpired.StateSynced {
			t.Errorf("expected StateSynced false when peer is inactive")
		}
	})
}

func BenchmarkHeartbeatEncode(b *testing.B) {
	frame := HeartbeatFrame{
		Magic:     [4]byte{'E', 'T', 'H', 'D'},
		EpochNs:   uint64(time.Now().UnixNano()),
		Role:      RoleLeader,
		Priority:  0,
		StateHash: 0xDEADBEEF,
	}
	clusterKey := "bench-token"
	b.ResetTimer()
	for b.Loop() {
		_ = frame.Encode(clusterKey)
	}
}

func BenchmarkHeartbeatDecode(b *testing.B) {
	frame := HeartbeatFrame{
		Magic:     [4]byte{'E', 'T', 'H', 'D'},
		EpochNs:   uint64(time.Now().UnixNano()),
		Role:      RoleLeader,
		Priority:  0,
		StateHash: 0xDEADBEEF,
	}
	clusterKey := "bench-token"
	data := frame.Encode(clusterKey)
	b.ResetTimer()
	for b.Loop() {
		_, _ = DecodeHeartbeatFrame(data, clusterKey)
	}
}

func getFreePortNum(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("get free udp port: %v", err)
	}
	_, port, err := net.SplitHostPort(l.LocalAddr().String())
	_ = l.Close()
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	return ":" + port
}

func TestElectionTiebreak_WildcardBindSymmetric(t *testing.T) {
	bindA := getFreePortNum(t)
	bindB := getFreePortNum(t)
	peerForA := "127.0.0.1" + bindB
	peerForB := "127.0.0.1" + bindA
	secret := "wildcard-tiebreak-secret"

	t.Run("startup election with equal priority and wildcard bind", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		electorA := NewElector(ElectorConfig{
			Bind:              bindA,
			Peer:              peerForA,
			Secret:            secret,
			Priority:          0,
			HeartbeatInterval: 25 * time.Millisecond,
			FailoverTimeout:   150 * time.Millisecond,
		})
		electorB := NewElector(ElectorConfig{
			Bind:              bindB,
			Peer:              peerForB,
			Secret:            secret,
			Priority:          0,
			HeartbeatInterval: 25 * time.Millisecond,
			FailoverTimeout:   150 * time.Millisecond,
		})

		go func() { _ = electorA.Run(ctx) }()
		go func() { _ = electorB.Run(ctx) }()

		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if electorA.IsLeader() != electorB.IsLeader() {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		if electorA.IsLeader() == electorB.IsLeader() {
			t.Fatalf("expected exactly one leader with wildcard binds, got A=%s B=%s", electorA.Role(), electorB.Role())
		}
	})

	t.Run("split-brain convergence with equal priority and wildcard bind", func(t *testing.T) {
		bindA2 := getFreePortNum(t)
		bindB2 := getFreePortNum(t)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		electorA := NewElector(ElectorConfig{
			Bind:              bindA2,
			Peer:              "127.0.0.1" + bindB2,
			Secret:            secret,
			Priority:          0,
			HeartbeatInterval: 25 * time.Millisecond,
			FailoverTimeout:   150 * time.Millisecond,
		})
		electorB := NewElector(ElectorConfig{
			Bind:              bindB2,
			Peer:              "127.0.0.1" + bindA2,
			Secret:            secret,
			Priority:          0,
			HeartbeatInterval: 25 * time.Millisecond,
			FailoverTimeout:   150 * time.Millisecond,
		})

		electorA.ForceRole(RoleLeader)
		electorB.ForceRole(RoleLeader)

		go func() { _ = electorA.Run(ctx) }()
		go func() { _ = electorB.Run(ctx) }()

		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if electorA.IsLeader() != electorB.IsLeader() {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)

		if electorA.IsLeader() == electorB.IsLeader() {
			t.Fatalf("expected split-brain to converge to exactly one leader, got A=%s B=%s", electorA.Role(), electorB.Role())
		}
	})
}

func TestElector_GuardsAndInvalidTransitions(t *testing.T) {
	secret := "guard-secret"
	var promoted atomic.Bool

	e := NewElector(ElectorConfig{
		Bind:              "127.0.0.1:7400",
		Peer:              "127.0.0.1:7401",
		Secret:            secret,
		Priority:          0,
		HeartbeatInterval: 50 * time.Millisecond,
		FailoverTimeout:   200 * time.Millisecond,
		OnPromote: func() {
			promoted.Store(true)
		},
	})

	// Transition to RoleUnknown or invalid role must be ignored
	e.transitionTo(RoleUnknown)
	e.transitionTo(Role(0x99))
	if e.Role() != RoleStandby {
		t.Fatalf("expected role to remain Standby, got %s", e.Role())
	}

	// Incoming heartbeat with invalid/unknown role must be ignored
	badRoleFrame := HeartbeatFrame{
		Magic:    [4]byte{'E', 'T', 'H', 'D'},
		EpochNs:  1,
		Role:     RoleUnknown,
		Priority: 0,
	}
	e.handleIncomingHeartbeat(badRoleFrame.Encode(secret), "127.0.0.1:7401")
	if st := e.Status(); st.PeerActive {
		t.Fatalf("expected RoleUnknown heartbeat to be ignored, got PeerActive=true")
	}

	// checkFailover must not promote when recent leader heartbeat was received
	leaderFrame := HeartbeatFrame{
		Magic:    [4]byte{'E', 'T', 'H', 'D'},
		EpochNs:  2,
		Role:     RoleLeader,
		Priority: 1,
	}
	e.handleIncomingHeartbeat(leaderFrame.Encode(secret), "127.0.0.1:7401")
	e.checkFailover()
	if e.IsLeader() {
		t.Fatalf("expected checkFailover not to promote after recent leader heartbeat")
	}

	// Close blocks subsequent promotion
	_ = e.Close()
	e.transitionTo(RoleLeader)
	if e.IsLeader() || promoted.Load() {
		t.Fatalf("expected closed elector to reject promotion")
	}
}
