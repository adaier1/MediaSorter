package store

import (
	"testing"

	"github.com/mediasorter/mediasorter/internal/config"
)

func TestSyncAllRegistersValidStoragesDespiteInvalidOnes(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager()
	err := mgr.SyncAll([]config.Storage{
		{ID: "before", Name: "before", Type: config.StorageLocal, Enabled: true, Path: dir},
		{ID: "broken", Name: "broken", Type: config.StorageLocal, Enabled: true, Path: ""},
		{ID: "local-media", Name: "本地媒体", Type: config.StorageLocal, Enabled: true, Path: dir},
		{ID: "disabled", Name: "disabled", Type: config.StorageLocal, Enabled: false, Path: ""},
	})
	if err == nil {
		t.Fatal("SyncAll returned nil error despite invalid storage, want aggregated error")
	}
	for _, id := range []string{"before", "local-media"} {
		if _, ok := mgr.Get(id); !ok {
			t.Errorf("valid storage %q was not registered after an earlier invalid storage", id)
		}
	}
	if _, ok := mgr.Get("broken"); ok {
		t.Errorf("invalid storage should not be registered")
	}
	if _, ok := mgr.Get("disabled"); ok {
		t.Errorf("disabled storage should not be registered")
	}
}
