package rardecode

import (
	"encoding/binary"
	"math/bits"
)

// rarSHA1 is SHA-1 as RAR 3.x and 4.x use it to derive keys. RAR's own code
// overwrites every whole block it hashes straight from the caller's buffer with
// the last 16 words of the message schedule. The password buffer is hashed
// 262144 times, so once password plus salt can span such a block (passwords
// from 29 characters) the derived key differs from plain SHA-1. unrar and 7-Zip
// reproduce this; without it a correct long password never opens the archive.
type rarSHA1 struct {
	h   [5]uint32
	n   uint64
	buf [64]byte
}

func newRarSHA1() rarSHA1 {
	return rarSHA1{h: [5]uint32{0x67452301, 0xEFCDAB89, 0x98BADCFE, 0x10325476, 0xC3D2E1F0}}
}

func (s *rarSHA1) block(p []byte, w *[80]uint32) {
	for i := 0; i < 16; i++ {
		w[i] = binary.BigEndian.Uint32(p[i*4:])
	}
	for i := 16; i < 80; i++ {
		w[i] = bits.RotateLeft32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
	}
	a, b, c, d, e := s.h[0], s.h[1], s.h[2], s.h[3], s.h[4]
	for i := 0; i < 80; i++ {
		var f, k uint32
		switch {
		case i < 20:
			f, k = b&c|^b&d, 0x5A827999
		case i < 40:
			f, k = b^c^d, 0x6ED9EBA1
		case i < 60:
			f, k = b&c|b&d|c&d, 0x8F1BBCDC
		default:
			f, k = b^c^d, 0xCA62C1D6
		}
		a, b, c, d, e = bits.RotateLeft32(a, 5)+f+e+k+w[i], a, bits.RotateLeft32(b, 30), c, d
	}
	s.h[0] += a
	s.h[1] += b
	s.h[2] += c
	s.h[3] += d
	s.h[4] += e
}

// write hashes p. With overwrite set, p is modified the way RAR does it.
func (s *rarSHA1) write(p []byte, overwrite bool) {
	var w [80]uint32
	j := int(s.n & 63)
	s.n += uint64(len(p))
	i := 0
	if j+len(p) > 63 {
		i = copy(s.buf[j:], p)
		s.block(s.buf[:], &w)
		for ; i+63 < len(p); i += 64 {
			s.block(p[i:], &w)
			if overwrite {
				for k := 0; k < 16; k++ {
					binary.LittleEndian.PutUint32(p[i+k*4:], w[64+k])
				}
			}
		}
		j = 0
	}
	copy(s.buf[j:], p[i:])
}

// sum returns the digest words without changing the running state.
func (s rarSHA1) sum() [5]uint32 {
	n := s.n
	pad := make([]byte, 0, 72)
	pad = append(pad, 0x80)
	for (n+uint64(len(pad)))&63 != 56 {
		pad = append(pad, 0)
	}
	pad = binary.BigEndian.AppendUint64(pad, n*8)
	s.write(pad, false)
	return s.h
}
