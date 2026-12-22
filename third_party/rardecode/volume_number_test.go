package rardecode

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"hash/crc32"
	"testing"
)

// block50 builds one RAR 5 block header with its checksum.
func block50(body ...byte) []byte {
	b := append([]byte{byte(len(body))}, body...)
	return append(binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(b)), b...)
}

func TestVolumeNumber(t *testing.T) {
	const password = "a password"
	salt := bytes.Repeat([]byte{7}, 16)
	const kdfCount = 4
	keys := calcKeys50([]byte(password), salt, 1<<kdfCount)

	// Seven filler bytes stand in for the locator record real archives carry.
	filler := []byte{6, 1, 1, 0, 0, 0, 0}
	main := func(fields ...byte) []byte {
		return block50(append(append([]byte{block5Arc, block5HasExtra, byte(len(filler))}, fields...), filler...)...)
	}
	encrypted := func(plain []byte) []byte {
		plain = append(plain, make([]byte, -len(plain)&15)...)
		block, err := aes.NewCipher(keys[0])
		if err != nil {
			t.Fatal(err)
		}
		iv := bytes.Repeat([]byte{9}, 16)
		out := make([]byte, len(plain))
		cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, plain)
		head := append([]byte{block5Encrypt, 0, 0, enc5CheckPresent, kdfCount}, salt...)
		return append(append(block50(append(head, keys[2]...)...), iv...), out...)
	}

	for _, tc := range []struct {
		name     string
		head     []byte
		password string
		number   int
		ok       bool
	}{
		{"first", main(arc5MultiVol), "", 0, true},
		{"later", main(arc5MultiVol|arc5VolNum, 5), "", 5, true},
		{"two-byte number", main(arc5MultiVol|arc5VolNum, 0xac, 0x02), "", 300, true},
		{"not a volume", main(0), "", 0, false},
		{"encrypted first", encrypted(main(arc5MultiVol)), password, 0, true},
		{"encrypted later", encrypted(main(arc5MultiVol|arc5VolNum, 56)), password, 56, true},
		{"encrypted, wrong password", encrypted(main(arc5MultiVol|arc5VolNum, 56)), "no", 0, false},
		{"encrypted, no password", encrypted(main(arc5MultiVol|arc5VolNum, 56)), "", 0, false},
		{"negative extra size", block50(1, 1, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01), "", 0, false},
		{"negative extra record size", block50(1, 1, 11, 0, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01, 0), "", 0, false},
		{"cut short", main(arc5MultiVol)[:6], "", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := append(bytes.Clone(signature50), tc.head...)
			number, ok := VolumeNumber(append(head, make([]byte, 40)...)[:max(len(head), 8)], tc.password)
			if number != tc.number || ok != tc.ok {
				t.Fatalf("got %d, %v, want %d, %v", number, ok, tc.number, tc.ok)
			}
		})
	}
	if _, ok := VolumeNumber([]byte("Rar!\x1a\x07\x00 an old archive"), password); ok {
		t.Fatal("RAR 4 has no number in front")
	}
}
