package main

import (
	"fmt"
	"os"
	"syscall"
)

const appUser = 1000

// dropRoot gives up administrator rights for good. The container starts with
// them only because Docker and NOMAD create mounted folders for root. Of the
// given paths, those owned by root are handed to the application's user first;
// folders are not searched, and links and other owners are left alone.
func dropRoot(paths ...string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil || !(info.IsDir() || info.Mode().IsRegular()) {
			continue
		}
		if owner, ok := info.Sys().(*syscall.Stat_t); ok && owner.Uid == 0 {
			// Some file systems have no owners. If it matters, the check for write access reports it.
			_ = os.Lchown(path, appUser, appUser)
		}
	}
	for _, err := range []error{syscall.Setgroups(nil), syscall.Setgid(appUser), syscall.Setuid(appUser)} {
		if err != nil {
			return fmt.Errorf("cannot switch to user %d: %w; allow the SETUID and SETGID capabilities, or start the container as user %d", appUser, err, appUser)
		}
	}
	return nil
}
