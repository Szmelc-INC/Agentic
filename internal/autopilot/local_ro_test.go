package autopilot

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRoDirs(t *testing.T) {
	base := t.TempDir()
	d1 := filepath.Join(base, "dir1")
	d2 := filepath.Join(base, "dir2")
	f1 := filepath.Join(base, "file1.txt")
	missing := filepath.Join(base, "nonexistent")

	for _, d := range []string{d1, d2} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(f1, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Set HOME so ~ expansion is deterministic
	home := t.TempDir()
	homedir := filepath.Join(home, "proj")
	if err := os.MkdirAll(homedir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)

	tests := []struct {
		name     string
		body     string
		wantBody string
		wantDirs []string
	}{
		{
			name:     "ro line removed from body",
			body:     "do stuff\nro: " + d1,
			wantBody: "do stuff",
			wantDirs: []string{d1},
		},
		{
			name:     "comma list multiple dirs",
			body:     "ro: " + d1 + "," + d2,
			wantBody: "",
			wantDirs: []string{d1, d2},
		},
		{
			name:     "duplicates kept once",
			body:     "ro: " + d1 + "," + d1,
			wantBody: "",
			wantDirs: []string{d1},
		},
		{
			name:     "relative path dropped",
			body:     "ro: ./relative/path",
			wantBody: "",
			wantDirs: nil,
		},
		{
			name:     "missing dir dropped",
			body:     "ro: " + missing,
			wantBody: "",
			wantDirs: nil,
		},
		{
			name:     "file not dir dropped",
			body:     "ro: " + f1,
			wantBody: "",
			wantDirs: nil,
		},
		{
			name:     "tilde expanded",
			body:     "ro: ~/proj",
			wantBody: "",
			wantDirs: []string{homedir},
		},
		{
			name:     "leading spaces on ro line",
			body:     "  ro: " + d1,
			wantBody: "",
			wantDirs: []string{d1},
		},
		{
			name:     "spaces around comma separator",
			body:     "ro: " + d1 + " , " + d2,
			wantBody: "",
			wantDirs: []string{d1, d2},
		},
		{
			name:     "multiple ro lines all removed",
			body:     "line1\nro: " + d1 + "\nro: " + d2 + "\nline2",
			wantBody: "line1\nline2",
			wantDirs: []string{d1, d2},
		},
		{
			name:     "non-ro lines preserved",
			body:     "just text\nanother line",
			wantBody: "just text\nanother line",
			wantDirs: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, dirs := roDirs(tt.body)
			if body != tt.wantBody {
				t.Errorf("body = %q, want %q", body, tt.wantBody)
			}
			if !reflect.DeepEqual(dirs, tt.wantDirs) {
				t.Errorf("dirs = %v, want %v", dirs, tt.wantDirs)
			}
		})
	}
}
