package httpapi

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

const snapshotMagic = "ZELSNAP1"
const snapshotChunk = 1 << 20
const maxSnapshotBytes int64 = 5 << 30

func snapshotKey(scope string) ([]byte, error) {
	path := os.Getenv("ZELODROID_SNAPSHOT_KEY_FILE")
	if path == "" {
		return nil, fmt.Errorf("snapshot encryption key file is not configured")
	}
	encoded, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("snapshot encryption key unavailable")
	}
	secret, err := hex.DecodeString(strings.TrimSpace(string(encoded)))
	if err != nil || len(secret) != 32 {
		return nil, fmt.Errorf("snapshot key must be 32 bytes encoded as hexadecimal")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(mac, "zelodroid-snapshot-v1/"+scope)
	return mac.Sum(nil), nil
}

func snapshotAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Every chunk authenticates its length and sequence. An authenticated empty
// final record distinguishes a complete archive from a truncated upload.
func encryptSnapshot(dst io.Writer, src io.Reader, key []byte) error {
	aead, err := snapshotAEAD(key)
	if err != nil {
		return err
	}
	header := make([]byte, len(snapshotMagic)+8)
	copy(header, snapshotMagic)
	if _, err := rand.Read(header[len(snapshotMagic):]); err != nil {
		return err
	}
	if _, err := dst.Write(header); err != nil {
		return err
	}
	buffer := make([]byte, snapshotChunk)
	var total int64
	for index := uint32(0); ; index++ {
		n, readErr := io.ReadFull(src, buffer)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return readErr
		}
		total += int64(n)
		if total > maxSnapshotBytes {
			return fmt.Errorf("snapshot exceeds maximum archive size")
		}
		if err := writeSnapshotChunk(dst, aead, header, index, buffer[:n]); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		if readErr == io.ErrUnexpectedEOF {
			return writeSnapshotChunk(dst, aead, header, index+1, nil)
		}
	}
}

func snapshotNonceAAD(header []byte, index, size uint32) ([]byte, []byte) {
	nonce := make([]byte, 12)
	copy(nonce, header[len(snapshotMagic):])
	binary.BigEndian.PutUint32(nonce[8:], index)
	aad := make([]byte, len(header)+8)
	copy(aad, header)
	binary.BigEndian.PutUint32(aad[len(header):], index)
	binary.BigEndian.PutUint32(aad[len(header)+4:], size)
	return nonce, aad
}

func writeSnapshotChunk(dst io.Writer, aead cipher.AEAD, header []byte, index uint32, plain []byte) error {
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(plain)))
	nonce, aad := snapshotNonceAAD(header, index, uint32(len(plain)))
	if _, err := dst.Write(length[:]); err != nil {
		return err
	}
	_, err := dst.Write(aead.Seal(nil, nonce, plain, aad))
	return err
}

func decryptSnapshot(dst io.Writer, src io.Reader, key []byte) error {
	aead, err := snapshotAEAD(key)
	if err != nil {
		return err
	}
	header := make([]byte, len(snapshotMagic)+8)
	if _, err := io.ReadFull(src, header); err != nil {
		return err
	}
	if string(header[:len(snapshotMagic)]) != snapshotMagic {
		return fmt.Errorf("unknown snapshot encryption format")
	}
	var total int64
	for index := uint32(0); ; index++ {
		var length [4]byte
		if _, err := io.ReadFull(src, length[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(length[:])
		if n > snapshotChunk {
			return fmt.Errorf("invalid encrypted snapshot record")
		}
		total += int64(n)
		if total > maxSnapshotBytes {
			return fmt.Errorf("snapshot exceeds maximum archive size")
		}
		sealed := make([]byte, int(n)+aead.Overhead())
		if _, err := io.ReadFull(src, sealed); err != nil {
			return err
		}
		nonce, aad := snapshotNonceAAD(header, index, n)
		plain, err := aead.Open(nil, nonce, sealed, aad)
		if err != nil {
			return fmt.Errorf("snapshot authentication failed")
		}
		if n == 0 {
			var tail [1]byte
			if _, err := src.Read(tail[:]); err != io.EOF {
				return fmt.Errorf("unexpected trailing snapshot bytes")
			}
			return nil
		}
		if _, err := dst.Write(plain); err != nil {
			return err
		}
	}
}
