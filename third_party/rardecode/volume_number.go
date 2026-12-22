package rardecode

import "bytes"

var signature50 = []byte("Rar!\x1a\x07\x01\x00")

// VolumeNumber reads the zero-based volume number a RAR 5 volume states about
// itself. head is the start of the volume; a few hundred bytes are enough. The
// password is only needed when the headers are encrypted. It reports false when
// head does not begin a RAR 5 volume, or cannot be read with that password.
func VolumeNumber(head []byte, password string) (int, bool) {
	rest, ok := bytes.CutPrefix(head, signature50)
	if !ok {
		return 0, false
	}
	a := newArchive50(&password)
	r := bytes.NewReader(rest)
	h, err := a.readBlockHeader(r)
	if err == nil && h.htype == block5Encrypt {
		if password == "" || a.parseEncryptionBlock(h.data) != nil {
			return 0, false
		}
		h, err = a.readBlockHeader(r)
	}
	if err != nil || h.htype != block5Arc {
		return 0, false
	}
	number := a.parseArcBlock(h)
	if !a.multi {
		return 0, false
	}
	if number == -1 {
		return 0, true // only the first volume leaves the number out
	}
	if number <= 0 || number > 1<<20 {
		return 0, false
	}
	return number, true
}
