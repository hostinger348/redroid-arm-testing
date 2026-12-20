package httpapi

import (
	"bytes"
	"testing"
)

func TestSnapshotAuthenticatedChunks(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	data := bytes.Repeat([]byte("profile-checkpoint"), 100000)
	var encrypted bytes.Buffer
	if err := encryptSnapshot(&encrypted, bytes.NewReader(data), key); err != nil {
		t.Fatal(err)
	}
	var restored bytes.Buffer
	if err := decryptSnapshot(&restored, bytes.NewReader(encrypted.Bytes()), key); err != nil || !bytes.Equal(restored.Bytes(), data) {
		t.Fatalf("checkpoint round trip: %v", err)
	}
	if bytes.Contains(encrypted.Bytes(), []byte("profile-checkpoint")) {
		t.Fatal("checkpoint plaintext in encrypted stream")
	}
	tampered := bytes.Clone(encrypted.Bytes())
	tampered[len(tampered)/2] ^= 1
	for name, input := range map[string][]byte{"tampered": tampered, "truncated": encrypted.Bytes()[:encrypted.Len()-1], "trailing": append(bytes.Clone(encrypted.Bytes()), 1)} {
		t.Run(name, func(t *testing.T) {
			if err := decryptSnapshot(&bytes.Buffer{}, bytes.NewReader(input), key); err == nil {
				t.Fatal("invalid checkpoint was accepted")
			}
		})
	}
	if err := decryptSnapshot(&bytes.Buffer{}, bytes.NewReader(encrypted.Bytes()), bytes.Repeat([]byte{9}, 32)); err == nil {
		t.Fatal("wrong key accepted")
	}
}
