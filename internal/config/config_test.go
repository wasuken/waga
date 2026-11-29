package config

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/owner/waga/internal/store"
)

func TestDefaultsAndSavedSettings(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "waga.db")
	if err := <-store.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := Load(ctx, db)
	if err != nil || got.DailyLimit != 20 || got.PageSize != 20 || got.LogRetentionDays != 30 || got.ServeAddr != "127.0.0.1:8090" {
		t.Fatalf("既定値 = %+v, err = %v", got, err)
	}
	if got.AIEndpoint != "http://127.0.0.1:8082" ||
		got.AIModel != "anthropic/nvidia_nim/nvidia/nemotron-3-ultra-550b-a55b" ||
		got.AIMaxTokens != 4096 || got.AITimeoutSec != 120 {
		t.Fatalf("AIの既定値 = %+v", got)
	}
	got.AIEndpoint, got.AIModel = "http://[::1]:8082", "test-model"
	got.AIMaxTokens, got.AITimeoutSec = 4096, 30
	got.DailyLimit, got.PageSize = 42, 12
	got.ServeAddr = "127.0.0.1:9090"
	if err := <-Save(ctx, db, got); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	loaded, err := Load(ctx, reopened)
	if err != nil || loaded != got {
		t.Fatalf("再読み込み = %+v, want %+v, err = %v", loaded, got, err)
	}
}
