package standalone

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestValidate(t *testing.T) {
	b := make([]byte, 121)
	copy(b, "\x7fELF\x02\x01\x01")
	for off, v := range map[int]uint16{16: 2, 18: 62, 20: 1, 24: 4096, 32: 64, 52: 64, 54: 56, 56: 1, 64: 1, 68: 5, 72: 120, 80: 4096, 96: 1, 104: 1} {
		binary.LittleEndian.PutUint16(b[off:], v)
	}
	check := func(data []byte, arch string, want bool) {
		t.Helper()
		if (Validate(bytes.NewReader(data), int64(len(data)), arch) == nil) != want {
			t.Fatalf("unexpected result for %s, %x", arch, data)
		}
	}
	check(b, "amd64", true)
	check(b, "arm64", false)
	check(b[:120], "amd64", false)
	for _, i := range []int{0, 4, 5, 16, 32, 56, 64, 68, 96} {
		bad := bytes.Clone(b)
		bad[i] = 0
		check(bad, "amd64", false)
	}
	b[18] = 183
	check(b, "arm64", true)
	copy(b[8:], "AI")
	check(b, "arm64", false)
}
