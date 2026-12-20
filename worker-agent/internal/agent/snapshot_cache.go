package agent

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const cacheMagic = "ZELOCCH1"
const cacheChunk = 1 << 20

var cacheKeyMu sync.Mutex

// A worker-local key encrypts the volume checkpoint cache. The canonical
// encrypted S3 digest is bound into the key derivation, so stale or modified
// local cache entries cannot be substituted for a different snapshot.
func localCacheKey(stateDir, scope string) ([]byte, error) {
	cacheKeyMu.Lock()
	defer cacheKeyMu.Unlock()
	dir := filepath.Join(stateDir, "snapshot-cache")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "key")
	secret, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		if _, err := file.Write(secret); err != nil {
			file.Close()
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(secret) != 32 {
		return nil, fmt.Errorf("invalid local snapshot cache key")
	}
	mac := hmac.New(sha256.New, secret)
	_, _ = io.WriteString(mac, "zelodroid-worker-cache-v1/"+scope)
	return mac.Sum(nil), nil
}

func cachePath(stateDir, backupID string) string {
	return filepath.Join(stateDir, "snapshot-cache", backupID+".enc")
}

func saveSnapshotCache(stateDir, dir, digest string, manifest snapshotManifest) error {
	key, err := localCacheKey(stateDir, manifest.Backup+"/"+manifest.Profile+"/"+digest)
	if err != nil {
		return err
	}
	dataPath := filepath.Join(dir, "cache-data.tar.gz")
	if err := writeSnapshotBundle(dataPath, manifest, dir, []string{"data.tar"}); err != nil {
		return err
	}
	source, err := os.Open(dataPath)
	if err != nil {
		return err
	}
	defer source.Close()
	file, err := os.CreateTemp(filepath.Dir(cachePath(stateDir, manifest.Backup)), "cache-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := encryptSnapshot(file, source, key); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), cachePath(stateDir, manifest.Backup))
}

func loadSnapshotCache(stateDir, dir string, payload snapshotPayload) (snapshotManifest, error) {
	var manifest snapshotManifest
	source, err := os.Open(cachePath(stateDir, payload.BackupID))
	if err != nil {
		return manifest, err
	}
	defer source.Close()
	key, err := localCacheKey(stateDir, payload.BackupID+"/"+payload.DeviceID+"/"+payload.SHA256)
	if err != nil {
		return manifest, err
	}
	path := filepath.Join(dir, "cache-data.tar.gz")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return manifest, err
	}
	err = decryptSnapshot(file, source, key)
	file.Close()
	if err != nil {
		return manifest, err
	}
	return readSnapshotBundle(path, dir, false)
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
	header := make([]byte, len(cacheMagic)+8)
	copy(header, cacheMagic)
	if _, err := rand.Read(header[len(cacheMagic):]); err != nil {
		return err
	}
	if _, err := dst.Write(header); err != nil {
		return err
	}
	buffer := make([]byte, cacheChunk)
	var total int64
	for index := uint32(0); ; index++ {
		n, readErr := io.ReadFull(src, buffer)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return readErr
		}
		total += int64(n)
		if total > maxSnapshotArchive {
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
	copy(nonce, header[len(cacheMagic):])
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
	header := make([]byte, len(cacheMagic)+8)
	if _, err := io.ReadFull(src, header); err != nil {
		return err
	}
	if string(header[:len(cacheMagic)]) != cacheMagic {
		return fmt.Errorf("unknown snapshot encryption format")
	}
	var total int64
	for index := uint32(0); ; index++ {
		var length [4]byte
		if _, err := io.ReadFull(src, length[:]); err != nil {
			return err
		}
		n := binary.BigEndian.Uint32(length[:])
		if n > cacheChunk {
			return fmt.Errorf("invalid encrypted snapshot record")
		}
		total += int64(n)
		if total > maxSnapshotArchive {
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
