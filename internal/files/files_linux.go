package files

import "os"

func rename(source, dest string) error { return os.Rename(source, dest) }

func syncDir(dir string) error {
	file, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
