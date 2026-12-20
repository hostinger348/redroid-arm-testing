package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotArchiveAndStorageMapping(t *testing.T) {
	const id = "d1439398-d3f3-426f-a4e9-43c65994d43c"
	dir := t.TempDir()
	out := t.TempDir()
	archive := filepath.Join(dir, "archive.gz")
	for _, name := range []string{"image.tar", "data.tar"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := snapshotManifest{Format: "oci-data-v1", Profile: id, Backup: id, Marker: "marker", BaseImage: "base", ImageID: "image"}
	if err := writeSnapshotArchive(archive, manifest, dir); err != nil {
		t.Fatal(err)
	}
	restored, err := readSnapshotArchive(archive, out)
	if err != nil || restored != manifest {
		t.Fatalf("manifest %v, error %v", restored, err)
	}
	for _, name := range []string{"image.tar", "data.tar"} {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil || string(data) != name {
			t.Fatalf("archive entry %s was not restored", name)
		}
	}
	storage := runtimeStorage{Volume: multiContainerName(id) + "-data-restore", Image: "zelodroid-restored:" + id + "-restore"}
	if err := saveRuntimeStorage(dir, id, storage); err != nil {
		t.Fatal(err)
	}
	if result, err := loadRuntimeStorage(dir, id, "base"); err != nil || result != storage {
		t.Fatalf("mapping did not survive: %+v %v", result, err)
	}
}
