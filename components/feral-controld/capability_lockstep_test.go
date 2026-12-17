package main

import (
	"os"
	"testing"
)

// LOCKSTEP with packages/go-service/build.sh: the recipe adds the package
// capability marker provides=('feral-controld-control-v1') only when
// components/feral-controld/control/ exists. Without the marker, every device
// holding control state refuses every image (ota-control-state.sh). build.sh
// and scripts/verify.sh also refuse a checkout that has relaywire/ but no
// control/. Change them together when that package is renamed or moved.
func TestControlCapabilityDirectoryLockstep(t *testing.T) {
	fi, err := os.Stat("control")
	if err != nil || !fi.IsDir() {
		t.Fatalf("components/feral-controld/control must exist (ffos keys the feral-controld-control-v1 marker on it): %v", err)
	}
}
