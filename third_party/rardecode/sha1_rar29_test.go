package rardecode

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"testing"
)

// plainAes30Params is the derivation as it was before the RAR quirk.
func plainAes30Params(pass []uint16, salt []byte) (key, iv []byte) {
	var p []byte
	for _, v := range pass {
		p = append(p, byte(v), byte(v>>8))
	}
	p = append(p, salt...)
	h := sha1.New()
	for i := 0; i < hashRounds; i++ {
		h.Write(p)
		h.Write([]byte{byte(i), byte(i >> 8), byte(i >> 16)})
		if i%(hashRounds/16) == 0 {
			iv = append(iv, h.Sum(nil)[19])
		}
	}
	d := h.Sum(nil)
	for i := 0; i < 16; i += 4 {
		key = append(key, d[i+3], d[i+2], d[i+1], d[i])
	}
	return key, iv
}

func TestRar3KeyShortPasswordUnchanged(t *testing.T) {
	salt, _ := hex.DecodeString("0102030405060708")
	for _, n := range []int{1, 8, 28} {
		pass := make([]uint16, n)
		for i := range pass {
			pass[i] = uint16('a' + i%26)
		}
		k, iv := calcAes30Params(pass, salt)
		wantK, wantIV := plainAes30Params(pass, salt)
		if !bytes.Equal(k, wantK) || !bytes.Equal(iv, wantIV) {
			t.Fatalf("%d characters: key changed", n)
		}
	}
}

func TestRar3KeyLongPasswordDiffers(t *testing.T) {
	salt, _ := hex.DecodeString("0102030405060708")
	for _, n := range []int{29, 32, 64} {
		pass := make([]uint16, n)
		for i := range pass {
			pass[i] = uint16('a' + i%26)
		}
		k, _ := calcAes30Params(pass, salt)
		if old, _ := plainAes30Params(pass, salt); bytes.Equal(k, old) {
			t.Fatalf("%d characters: RAR's own hashing is not reproduced", n)
		}
	}
}
