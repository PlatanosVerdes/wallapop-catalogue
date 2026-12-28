// Package inbox watches the accounts' conversations and remembers what was told and answered.
package inbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// save replaces the file whole. It holds private conversations, so only the owner reads it.
func save(path string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", path, err)
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	// Without the sync a power cut can leave the new name on an empty file.
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// load leaves data as it was when there is no file yet.
func load(path string, data any) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, data); err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	return nil
}
