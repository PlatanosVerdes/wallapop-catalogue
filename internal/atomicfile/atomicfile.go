// Package atomicfile replaces private files whole, so a crash or a full disk leaves the old one.
package atomicfile

import (
	"errors"
	"os"
)

// Write leaves the file readable only by its owner. Two writers of the same path must take turns.
func Write(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := writeSynced(tmp, data); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	// Without the sync a power cut can leave the new name on an empty file.
	return errors.Join(err, f.Sync(), f.Close())
}
