package ha

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

const (
	// Magic is the protocol identifier for heartbeat frames.
	Magic = "ETHD"

	// FrameSizeV1 is the payload size for legacy/v1 frames without priority (37 bytes).
	FrameSizeV1 = 37 // 4B magic + 8B epoch + 1B role + 8B stateHash + 16B token

	// FrameSizeV2 is the payload size for v2 frames with priority (41 bytes).
	FrameSizeV2 = 41
)

var (
	ErrInvalidFrameSize = errors.New("invalid heartbeat frame size")
	ErrInvalidMagic     = errors.New("invalid heartbeat magic")
	ErrInvalidToken     = errors.New("invalid heartbeat cluster token")
)

// Role represents the high availability cluster role.
type Role uint8

const (
	RoleUnknown Role = 0x00
	RoleLeader  Role = 0x01
	RoleStandby Role = 0x02
)

func (r Role) String() string {
	switch r {
	case RoleLeader:
		return "LEADER"
	case RoleStandby:
		return "STANDBY"
	default:
		return "UNKNOWN"
	}
}

// HeartbeatFrame represents the fixed-size binary heartbeat payload.
type HeartbeatFrame struct {
	Magic        [4]byte
	EpochNs      uint64
	Role         Role
	Priority     int32
	StateHash    uint64
	ClusterToken [16]byte
}

// ComputeClusterToken computes a 16-byte HMAC-SHA256 authentication token.
func ComputeClusterToken(secret string, data []byte) [16]byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(data)
	sum := mac.Sum(nil)
	var token [16]byte
	copy(token[:], sum[:16])
	return token
}

// Encode marshals the HeartbeatFrame into a 41-byte binary frame (v2).
func (f *HeartbeatFrame) Encode(secret string) []byte {
	buf := make([]byte, FrameSizeV2)
	copy(buf[0:4], f.Magic[:])
	binary.BigEndian.PutUint64(buf[4:12], f.EpochNs)
	buf[12] = byte(f.Role)
	binary.BigEndian.PutUint32(buf[13:17], uint32(f.Priority)) //nolint:gosec // bit pattern preservation for int32
	binary.BigEndian.PutUint64(buf[17:25], f.StateHash)
	token := ComputeClusterToken(secret, buf[:25])
	copy(buf[25:41], token[:])
	f.ClusterToken = token
	return buf
}

// DecodeHeartbeatFrame unmarshals and validates a heartbeat frame.
func DecodeHeartbeatFrame(data []byte, secret string) (*HeartbeatFrame, error) {
	if len(data) != FrameSizeV1 && len(data) != FrameSizeV2 {
		return nil, ErrInvalidFrameSize
	}
	if string(data[:4]) != Magic {
		return nil, ErrInvalidMagic
	}

	f := &HeartbeatFrame{}
	copy(f.Magic[:], data[:4])
	f.EpochNs = binary.BigEndian.Uint64(data[4:12])
	f.Role = Role(data[12])

	if len(data) == FrameSizeV2 {
		f.Priority = int32(binary.BigEndian.Uint32(data[13:17])) //nolint:gosec // bit pattern preservation for int32
		f.StateHash = binary.BigEndian.Uint64(data[17:25])
		copy(f.ClusterToken[:], data[25:41])

		expectedToken := ComputeClusterToken(secret, data[:25])
		if !hmac.Equal(f.ClusterToken[:], expectedToken[:]) {
			return nil, ErrInvalidToken
		}
	} else {
		// FrameSizeV1 (37 bytes)
		f.Priority = 0
		f.StateHash = binary.BigEndian.Uint64(data[13:21])
		copy(f.ClusterToken[:], data[21:37])

		expectedToken := ComputeClusterToken(secret, data[:21])
		if !hmac.Equal(f.ClusterToken[:], expectedToken[:]) {
			return nil, ErrInvalidToken
		}
	}

	return f, nil
}
