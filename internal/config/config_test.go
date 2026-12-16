package config

import "testing"

func TestVimEditorConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := Write(dir, Config{Editor: EditorMode("vim")}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ResolveEditor(); got != EditorMode("vim") {
		t.Fatalf("editor = %q, want vim", got)
	}
}
