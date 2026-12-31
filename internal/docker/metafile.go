package docker

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// ReadMetaFile reads a VM's vm.json. A VM can be without one (made before
// there was any): its folder has other files then, and data is nil. A folder
// that is empty or missing is on a disk that isn't mounted: an error.
func ReadMetaFile(path string) (data []byte, err error) {
	data, err = os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if files, _ := os.ReadDir(filepath.Dir(path)); len(files) > 0 {
			return nil, nil
		}
	}
	return data, err
}
