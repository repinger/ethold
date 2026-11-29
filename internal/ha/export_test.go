package ha

import "encoding/binary"

// ForceRole overrides the current role directly, useful in unit tests.
func (e *Elector) ForceRole(r Role) {
	e.transitionTo(r)
}

// EncodeV1 marshals the HeartbeatFrame into a 37-byte binary frame (v1).
func (f *HeartbeatFrame) EncodeV1(secret string) []byte {
	buf := make([]byte, FrameSizeV1)
	copy(buf[0:4], f.Magic[:])
	binary.BigEndian.PutUint64(buf[4:12], f.EpochNs)
	buf[12] = byte(f.Role)
	binary.BigEndian.PutUint64(buf[13:21], f.StateHash)
	token := ComputeClusterToken(secret, buf[:21])
	copy(buf[21:37], token[:])
	f.ClusterToken = token
	return buf
}
