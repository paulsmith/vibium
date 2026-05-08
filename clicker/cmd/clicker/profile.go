package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/vibium/clicker/internal/paths"
)

func resolveProfileDefaults() error {
	if profileDir != "" {
		return nil
	}
	if sessionName != "" {
		dir, err := managedProfileDir("sessions", sessionName)
		if err != nil {
			return err
		}
		profileDir = dir
		return nil
	}
	if chromeProfileName != "" {
		source, err := localChromeProfileDir(chromeProfileName)
		if err != nil {
			return err
		}
		dest, err := managedProfileDir("chrome-profiles", chromeProfileName)
		if err != nil {
			return err
		}
		if err := copyChromeProfile(source, dest); err != nil {
			return err
		}
		profileDir = dest
	}
	return nil
}

func managedProfileDir(kind, name string) (string, error) {
	cacheDir, err := paths.GetCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cacheDir, kind, safeProfileName(name)), nil
}

func safeProfileName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "default"
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "..", "_")
	return replacer.Replace(name)
}

func localChromeProfileDir(name string) (string, error) {
	base, err := localChromeUserDataDir()
	if err != nil {
		return "", err
	}
	profilePath := filepath.Join(base, name)
	if _, err := os.Stat(profilePath); err == nil {
		return profilePath, nil
	}
	return "", fmt.Errorf("Chrome profile not found: %s", profilePath)
}

func localChromeUserDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Google", "Chrome"), nil
	case "windows":
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			return filepath.Join(localAppData, "Google", "Chrome", "User Data"), nil
		}
		return filepath.Join(home, "AppData", "Local", "Google", "Chrome", "User Data"), nil
	default:
		return filepath.Join(home, ".config", "google-chrome"), nil
	}
}

func copyChromeProfile(source, dest string) error {
	if err := os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		return copyProfileFile(path, target)
	})
}

func copyProfileFile(source, dest string) error {
	in, err := os.Open(source)
	if err != nil {
		return nil
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
