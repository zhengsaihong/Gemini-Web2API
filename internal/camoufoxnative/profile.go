package camoufoxnative

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
)

const profilePrefix = "gemini-web2api-camoufox-"
const profileLockName = ".gemini-web2api-profile.lock"

func createProfile() (string, *flock.Flock, error) {
	profile, err := os.MkdirTemp("", profilePrefix+"*")
	if err != nil {
		return "", nil, fmt.Errorf("创建 Camoufox profile: %w", err)
	}
	lock := flock.New(filepath.Join(profile, profileLockName))
	locked, err := lock.TryLock()
	if err != nil || !locked {
		_ = os.RemoveAll(profile)
		return "", nil, errors.Join(errors.New("锁定 Camoufox profile"), err)
	}
	return profile, lock, nil
}

func removeProfile(profile string, lock *flock.Flock) error {
	if lock != nil {
		if err := lock.Unlock(); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := os.RemoveAll(profile)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("删除 Camoufox profile: %w", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
