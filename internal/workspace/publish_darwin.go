package workspace

import "golang.org/x/sys/unix"

func publishWorkspace(from, to string) error {
	return unix.RenamexNp(from, to, unix.RENAME_EXCL)
}
