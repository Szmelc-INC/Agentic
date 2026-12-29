package gpulease

import (
	"os"
	"path/filepath"

	"github.com/Szmelc-INC/Agentic/internal/gpugate"
	"github.com/Szmelc-INC/Agentic/internal/sys"
)

// Dir is where the leases live: gpu-lease/ next to the gate's state file.
func Dir() string { return filepath.Join(filepath.Dir(gpugate.StatePath()), "gpu-lease") }

func lock(f *os.File) error            { return sys.Lock(f) }
func tryLock(f *os.File) (bool, error) { return sys.TryLock(f) }
