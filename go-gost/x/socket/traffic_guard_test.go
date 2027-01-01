package socket

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-gost/x/kernel"
	"github.com/go-gost/x/service"
)

func TestTrafficPauseMarker(t *testing.T) {
	defer service.SetTrafficPaused(false)
	dir := t.TempDir()
	path := filepath.Join(dir, ".traffic-paused")
	m := kernel.NewManager(dir)
	for _, value := range []bool{true, true, false, false} {
		if err := setTrafficPause(path, m, value); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); (err == nil) != value {
			t.Fatalf("wrong marker state %v", err)
		}
	}
	if err := handleTrafficPause(map[string]any{"paused": "false"}); err == nil {
		t.Fatal("accepted malformed command")
	}
}
