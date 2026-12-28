// Package inbox watches the accounts' conversations and remembers what was told and answered.
package inbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
)

func save(path string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", path, err)
	}
	return atomicfile.Write(path, raw)
}

// load answers an empty value when there is no file yet, and with an error when there is one it cannot
// read. That one is moved aside: stopping the service over it would only make it restart for ever.
func load[T any](path string) (T, error) {
	var data, none T
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &data)
	}
	if err != nil {
		return none, errors.Join(fmt.Errorf("reading %s: %w", path, err), os.Rename(path, path+".unreadable"))
	}
	return data, nil
}
