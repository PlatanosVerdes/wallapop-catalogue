package atomicfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Unreadable is added to the name of a file that was moved aside.
const Unreadable = ".unreadable"

func SaveJSON(path string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", path, err)
	}
	return Write(path, raw)
}

// ReadJSON answers an empty value when there is no file yet, and with an error when there is one it
// cannot read.
func ReadJSON[T any](path string) (T, error) {
	var data, none T
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &data)
	}
	if err != nil {
		return none, fmt.Errorf("reading %s: %w", path, err)
	}
	return data, nil
}

// LoadJSON is ReadJSON, and moves aside a file it cannot read: stopping the service over it would only
// make it restart for ever.
func LoadJSON[T any](path string) (T, error) {
	data, err := ReadJSON[T](path)
	if err != nil {
		err = errors.Join(err, os.Rename(path, path+Unreadable))
	}
	return data, err
}
