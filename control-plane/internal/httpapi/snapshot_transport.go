package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/zelodroid/control-plane/internal/httpx"
)

type snapshotObject struct {
	id, tenant, profile uuid.UUID
	ref, digest         string
	size                int64
}

func (s snapshotObject) scope() string {
	return s.tenant.String() + "/" + s.profile.String() + "/" + s.id.String()
}
func (s snapshotObject) objectKey() string {
	return s.tenant.String() + "/snapshots/" + s.profile.String() + "/" + s.id.String() + ".zelo"
}

func openVerifiedSnapshot(ctx context.Context, store *s3Artifacts, item snapshotObject) (*os.File, error) {
	if item.ref != "s3://"+store.bucket+"/"+item.objectKey() || item.size <= 0 || item.size > maxSnapshotBytes+(16<<20) {
		return nil, fmt.Errorf("invalid snapshot storage metadata")
	}
	object, err := store.client.GetObject(ctx, store.bucket, item.objectKey(), minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	defer object.Close()
	file, err := os.CreateTemp("", "zelodroid-encrypted-snapshot-")
	if err != nil {
		return nil, err
	}
	valid := false
	defer func() {
		if !valid {
			file.Close()
			os.Remove(file.Name())
		}
	}()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(object, item.size+1))
	if err != nil {
		return nil, err
	}
	if size != item.size || hex.EncodeToString(hash.Sum(nil)) != item.digest {
		return nil, fmt.Errorf("snapshot digest or size verification failed")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	valid = true
	return file, nil
}

func closeSnapshotFile(file *os.File) { file.Close(); os.Remove(file.Name()) }

func (a *API) workerUploadSnapshot(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	commandID, err := routeID(r, "command_id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	store, err := configuredArtifactStore()
	if err != nil || store == nil {
		httpx.Fail(w, r, 503, "artifact_unavailable", "Snapshot storage is unavailable.")
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	var item snapshotObject
	var uploaded bool
	err = tx.QueryRow(r.Context(), `SELECT b.id,b.tenant_id,b.profile_id,COALESCE(b.storage_ref,''),COALESCE(b.sha256,''),b.size_bytes,b.artifact_uploaded FROM backups b JOIN worker_commands c ON c.id=b.command_id WHERE c.id=$1 AND c.worker_id=$2 AND c.type='backup.create' AND c.state='dispatched' AND b.state='running' AND b.snapshot_format='oci-data-v1' AND EXISTS(SELECT 1 FROM leases l WHERE l.profile_id=b.profile_id AND l.worker_id=$2 AND l.state='active' AND l.expires_at>now()) FOR UPDATE OF b`, commandID, workerID).Scan(&item.id, &item.tenant, &item.profile, &item.ref, &item.digest, &item.size, &uploaded)
	if err != nil {
		httpx.Fail(w, r, 403, "snapshot_forbidden", "No active snapshot capture belongs to this command.")
		return
	}
	if uploaded {
		httpx.WriteJSON(w, 200, map[string]any{"storage_ref": item.ref, "sha256": item.digest, "size_bytes": item.size})
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(12 * time.Minute))
	key, err := snapshotKey(item.scope())
	if err != nil {
		httpx.Fail(w, r, 503, "snapshot_key_unavailable", "Snapshot encryption is unavailable.")
		return
	}
	file, err := os.CreateTemp("", "zelodroid-encrypted-snapshot-")
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer closeSnapshotFile(file)
	hash := sha256.New()
	r.Body = http.MaxBytesReader(w, r.Body, maxSnapshotBytes)
	if err := encryptSnapshot(io.MultiWriter(file, hash), r.Body, key); err != nil {
		httpx.Fail(w, r, 422, "snapshot_invalid", "Snapshot archive could not be authenticated and stored.")
		return
	}
	stat, err := file.Stat()
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	item.size = stat.Size()
	item.digest = hex.EncodeToString(hash.Sum(nil))
	item.ref = "s3://" + store.bucket + "/" + item.objectKey()
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := store.client.PutObject(r.Context(), store.bucket, item.objectKey(), file, item.size, minio.PutObjectOptions{ContentType: "application/octet-stream"}); err != nil {
		a.logger.Warn("snapshot upload failed", "error", err)
		httpx.Fail(w, r, 503, "artifact_unavailable", "Snapshot storage failed.")
		return
	}
	if _, err := tx.Exec(r.Context(), `UPDATE backups SET storage_ref=$2,sha256=$3,size_bytes=$4,artifact_uploaded=true WHERE id=$1`, item.id, item.ref, item.digest, item.size); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 201, map[string]any{"storage_ref": item.ref, "sha256": item.digest, "size_bytes": item.size})
}

func (a *API) workerDownloadSnapshot(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	commandID, err := routeID(r, "command_id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	var item snapshotObject
	err = a.pool.QueryRow(r.Context(), `SELECT b.id,b.tenant_id,b.profile_id,b.storage_ref,b.sha256,b.size_bytes FROM restores r JOIN backups b ON b.id=r.backup_id JOIN worker_commands c ON c.id=r.command_id WHERE c.id=$1 AND c.worker_id=$2 AND c.type='backup.restore' AND c.state='dispatched' AND r.state='running' AND b.state='completed' AND b.snapshot_format='oci-data-v1' AND b.artifact_uploaded AND b.expires_at>now() AND EXISTS(SELECT 1 FROM leases l WHERE l.profile_id=b.profile_id AND l.worker_id=$2 AND l.state='active' AND l.expires_at>now())`, commandID, workerID).Scan(&item.id, &item.tenant, &item.profile, &item.ref, &item.digest, &item.size)
	if err != nil {
		httpx.Fail(w, r, 403, "snapshot_forbidden", "No authorized restore artifact belongs to this command.")
		return
	}
	store, err := configuredArtifactStore()
	if err != nil || store == nil {
		httpx.Fail(w, r, 503, "artifact_unavailable", "Snapshot storage is unavailable.")
		return
	}
	if r.Method == http.MethodHead {
		stat, err := store.client.StatObject(r.Context(), store.bucket, item.objectKey(), minio.StatObjectOptions{})
		if err != nil || item.ref != "s3://"+store.bucket+"/"+item.objectKey() || stat.Size != item.size {
			httpx.Fail(w, r, 502, "artifact_unavailable", "Canonical snapshot object is missing or has invalid size.")
			return
		}
		w.Header().Set("X-ZeloDroid-Sha256", item.digest)
		w.WriteHeader(200)
		return
	}
	key, err := snapshotKey(item.scope())
	if err != nil {
		httpx.Fail(w, r, 503, "snapshot_key_unavailable", "Snapshot encryption is unavailable.")
		return
	}
	encrypted, err := openVerifiedSnapshot(r.Context(), store, item)
	if err != nil {
		httpx.Fail(w, r, 502, "artifact_unavailable", "Snapshot data could not be verified.")
		return
	}
	defer closeSnapshotFile(encrypted)
	plain, err := os.CreateTemp("", "zelodroid-restore-snapshot-")
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer closeSnapshotFile(plain)
	if err := decryptSnapshot(plain, encrypted, key); err != nil {
		httpx.Fail(w, r, 502, "artifact_invalid", "Snapshot authentication failed.")
		return
	}
	stat, err := plain.Stat()
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := plain.Seek(0, io.SeekStart); err != nil {
		a.mapError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.Copy(w, plain)
}
