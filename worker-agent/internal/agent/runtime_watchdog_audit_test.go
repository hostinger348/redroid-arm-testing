package agent

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestWatchdogReconcilesReplacedLeaseAndRetryVolume(t *testing.T) {
	const id = "d1439398-d3f3-426f-a4e9-43c65994d43c"
	const oldLease = "d1439398-d3f3-426f-a4e9-43c65994d43d"
	const newLease = "d1439398-d3f3-426f-a4e9-43c65994d43e"
	a := New(Config{StateDir: t.TempDir()})
	a.workerID = oldLease
	if err := saveRuntimeWatch(a.cfg.StateDir, runtimeWatchRecord{DeviceID: id, LeaseID: oldLease, Reason: "normal_stop", Removed: true}); err != nil {
		t.Fatal(err)
	}
	previous := runCommand
	t.Cleanup(func() { runCommand = previous })
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch args[0] {
		case "ps":
			if !strings.Contains(strings.Join(args, " "), runtimeWorkerLabel+"="+a.workerID) {
				t.Fatal("inventory lacks worker ownership filter")
			}
			return []byte(multiContainerName(id) + " " + newLease), nil
		case "inspect":
			return []byte(retryVolumeName(id, newLease)), nil
		default:
			t.Fatalf("unexpected command %v", args)
			return nil, nil
		}
	}
	a.reconcileUntrackedRuntimes(context.Background(), RuntimeConfig{DockerBinary: "docker"})
	data, err := os.ReadFile(runtimeWatchPath(a.cfg.StateDir, id))
	if err != nil {
		t.Fatal(err)
	}
	var record runtimeWatchRecord
	if err := json.Unmarshal(data, &record); err != nil || record.LeaseID != newLease || record.Attempt != 2 || record.PendingSince == nil || record.Removed {
		t.Fatalf("incorrect replacement journal: %s (%v)", data, err)
	}
}
