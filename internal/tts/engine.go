package tts

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

//go:embed worker.py
var workerPy []byte

// Engine is one speech model.
type Engine struct {
	Name     string
	About    string
	License  string
	GPU      bool
	NeedVRAM uint64   // free VRAM required before loading
	Packages []string // pinned, installed by `tts setup`
	Female   []string // voices; the first one is the default
	Male     []string
	Spell    bool // spell Polish numbers: the model misreads digits
}

// Engines are the models `tts` can run; how they were picked: docs/tts.md.
var Engines = map[string]Engine{
	"supertonic": {
		Name: "supertonic", About: "Supertonic 3 on the CPU: always available, about 6x faster than real time", License: "OpenRAIL-M",
		Packages: []string{"supertonic==1.3.1"},
		Female:   []string{"F1", "F2", "F3", "F4", "F5"}, Male: []string{"M1", "M2", "M3", "M4", "M5"}, Spell: true,
	},
}

// EngineNames is sorted.
func EngineNames() []string {
	var out []string
	for n := range Engines {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// OpenAI's voice names, so that clients with a fixed voice list work.
var (
	openaiFemale = strings.Fields("alloy coral nova sage shimmer marin")
	openaiMale   = strings.Fields("ash ballad echo fable onyx verse cedar")
)

// Voices lists the engine's own voices.
func (e Engine) Voices() []string { return append(slices.Clone(e.Female), e.Male...) }

// Voice resolves a request's voice: "" or "default", an own name, "female"/"male", or an OpenAI name.
func (e Engine) Voice(name string) (string, error) {
	low := strings.ToLower(name)
	pick := func(own []string, i int) (string, error) {
		if len(own) == 0 {
			return "", fmt.Errorf("%s has no such voice as %q (have %s)", e.Name, name, strings.Join(e.Voices(), ", "))
		}
		return own[i%len(own)], nil
	}
	switch low {
	case "", "default":
		return e.Voices()[0], nil
	case "female":
		return pick(e.Female, 0)
	case "male":
		return pick(e.Male, 0)
	}
	for _, v := range e.Voices() {
		if strings.EqualFold(v, name) {
			return v, nil
		}
	}
	if i := slices.Index(openaiFemale, low); i >= 0 {
		return pick(e.Female, i)
	}
	if i := slices.Index(openaiMale, low); i >= 0 {
		return pick(e.Male, i)
	}
	return pick(nil, 0)
}

// Dir is the engine's virtualenv.
func (e Engine) Dir() string { return filepath.Join(DataDir(), "venvs", e.Name) }

func (e Engine) python() string { return filepath.Join(e.Dir(), "bin", "python") }

// Ready reports whether `tts setup` finished for the pinned packages.
func (e Engine) Ready() bool {
	b, err := os.ReadFile(filepath.Join(e.Dir(), ".tts-ok"))
	return err == nil && string(b) == strings.Join(e.Packages, "\n")
}

// command is the worker's argv. The script is written next to the venvs, so it always matches the binary.
func (e Engine) command() ([]string, error) {
	if !e.Ready() {
		return nil, fmt.Errorf("engine %s is not installed: run `tts setup %s`", e.Name, e.Name)
	}
	p := filepath.Join(DataDir(), "worker.py")
	if old, err := os.ReadFile(p); err != nil || string(old) != string(workerPy) {
		if err := writeFile(p, workerPy); err != nil {
			return nil, err
		}
	}
	return []string{e.python(), "-I", p, e.Name}, nil
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
