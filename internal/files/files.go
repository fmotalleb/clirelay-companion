package files

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func Read(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return errors.New("invalid application data")
	}
	return nil
}

func JSON(path string, src any) error {
	data, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return Write(path, append(data, '\n'), 0600)
}

func Write(path string, data []byte, mode os.FileMode) error {
	return Replace(path, mode, func(file *os.File) error {
		_, err := file.Write(data)
		return err
	})
}

func Replace(path string, mode os.FileMode, fill func(*os.File) error) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cliagent-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(mode); err == nil {
		err = fill(tmp)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

func Copy(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	return Replace(dest, 0755, func(out *os.File) error {
		_, err := io.Copy(out, in)
		return err
	})
}
