// Package standalone checks native Linux executables without loading them.
package standalone

import (
	"encoding/binary"
	"errors"
	"io"
)

// Validate requires a bounded ELF64 program table and an entry point in
// file-backed executable code. Unknown architecture is for inspection only.
func Validate(r io.ReaderAt, size int64, arch string) error {
	invalid := errors.New("invalid standalone Linux executable")
	var h [64]byte
	if _, err := r.ReadAt(h[:], 0); err != nil {
		return invalid
	}
	le := binary.LittleEndian
	kind, machine := le.Uint16(h[16:]), le.Uint16(h[18:])
	if string(h[:7]) != "\x7fELF\x02\x01\x01" || (h[7] != 0 && h[7] != 3) || string(h[8:10]) == "AI" || (kind != 2 && kind != 3) || le.Uint32(h[20:]) != 1 || le.Uint16(h[52:]) != 64 || le.Uint16(h[54:]) != 56 {
		return invalid
	}
	if !(machine == 62 && (arch == "" || arch == "amd64") || machine == 183 && (arch == "" || arch == "arm64")) {
		return errors.New("unsupported ELF architecture")
	}
	entry, offset, count := le.Uint64(h[24:]), le.Uint64(h[32:]), le.Uint16(h[56:])
	if entry == 0 || size < 64 || offset < 64 || offset > uint64(size) || count > 1024 || uint64(count)*56 > uint64(size)-offset {
		return invalid
	}
	found := false
	for i := 0; i < int(count); i++ {
		var ph [56]byte
		if _, err := r.ReadAt(ph[:], int64(offset)+int64(i)*56); err != nil {
			return invalid
		}
		if le.Uint32(ph[:]) != 1 {
			continue
		}
		off, addr, n := le.Uint64(ph[8:]), le.Uint64(ph[16:]), le.Uint64(ph[32:])
		if off > uint64(size) || n > uint64(size)-off || n > le.Uint64(ph[40:]) {
			return invalid
		}
		if le.Uint32(ph[4:])&1 != 0 && entry >= addr && entry-addr < n {
			found = true
		}
	}
	if !found {
		return invalid
	}
	return nil
}
