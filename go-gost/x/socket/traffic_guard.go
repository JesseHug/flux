package socket

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/go-gost/x/identity"
	"github.com/go-gost/x/kernel"
	"github.com/go-gost/x/service"
)

func trafficPausePath() string { return filepath.Join(identity.DataDir(), ".traffic-paused") }

// LoadTrafficPause runs before the first listener serves or a kernel is restored.
func LoadTrafficPause() error {
	_, err := os.Stat(trafficPausePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	service.SetTrafficPaused(true)
	kernel.Default().SetTrafficPaused(true)
	return nil
}

// The marker belongs to the agent data directory and survives upgrades.
// Only the panel knows the billing boundary and any usage corrections.
func setTrafficPause(path string, manager *kernel.Manager, paused bool) error {
	if paused {
		if err := os.WriteFile(path, []byte("paused\n"), 0600); err != nil {
			return err
		}
	} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	service.SetTrafficPaused(paused)
	manager.SetTrafficPaused(paused)
	return nil
}

func handleTrafficPause(data any) error {
	req, ok := data.(map[string]any)
	if !ok {
		return errors.New("缺少流量保护参数")
	}
	paused, ok := req["paused"].(bool)
	if !ok {
		return errors.New("无效的流量保护状态")
	}
	return setTrafficPause(trafficPausePath(), kernel.Default(), paused)
}
