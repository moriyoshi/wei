package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/moriyoshi/wei/packaging/wsl/msix/launcher/internal/check"
)

func start() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	folder := filepath.Join(home, ".wei", "wsl", "wei")
	return startup(exe, folder, registration, setupWindow, importImage, check.ConfigureAccount, func() error { return supervise(distro, check.Hold, desktopAction(exe)) })
}

// Registration identity protects a retry from targeting another installation
// that happens to have the same name. Never use the registry path as a command.
func registration(name string) (string, error) {
	exists, err := check.IsRegistered(name)
	if err != nil || !exists {
		return "", err
	}
	root, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Lxss`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return "", err
	}
	defer root.Close()
	keys, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return "", err
	}
	for _, key := range keys {
		k, err := registry.OpenKey(root, key, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		n, _, _ := k.GetStringValue("DistributionName")
		base, _, e := k.GetStringValue("BasePath")
		k.Close()
		if strings.EqualFold(n, name) && e == nil && base != "" {
			return filepath.Clean(strings.TrimPrefix(base, `\\?\`)), nil
		}
	}
	return "", errors.New("Could not confirm the registered wei distribution location.")
}

func startup(exe, folder string, registered func(string) (string, error), show func(installer) (bool, error), importWSL func(string, string) error, configure func(string, string, []byte) error, resume func() error) error {
	base, err := registered(distro)
	if err != nil {
		return err
	}
	pending := folder + ".setup-pending"
	if base != "" {
		if !strings.EqualFold(base, folder) {
			return resume()
		}
		if _, err := os.Lstat(pending); errors.Is(err, os.ErrNotExist) {
			return resume()
		} else if err != nil {
			return err
		}
	} else if !check.ImagePresent(exe) {
		return errors.New("Missing or empty wei.wsl beside launcher.exe")
	}
	installed, err := show(func(ctx context.Context, user string, hash []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := registered(distro)
		if err != nil {
			return err
		}
		if current != base {
			return errors.New("WSL registration changed during setup. Reopen wei.")
		}
		if base == "" {
			if err := os.MkdirAll(filepath.Dir(folder), 0700); err != nil {
				return err
			}
			if err := os.Mkdir(folder, 0700); err != nil {
				return errors.New("Cannot create the wei distribution folder. Check ~/.wei/wsl/wei for an earlier installation.")
			}
			marker, err := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				_ = os.Remove(folder)
				return err
			}
			if err := marker.Close(); err != nil {
				return err
			}
			if err := importWSL(folder, filepath.Join(filepath.Dir(exe), check.ImageName)); err != nil {
				// Only remove our marker and empty directory if no registration exists.
				if after, e := registered(distro); e == nil && after == "" {
					_ = os.Remove(pending)
					_ = os.Remove(folder)
				}
				return err
			}
		}
		current, err = registered(distro)
		if err != nil {
			return err
		}
		if !strings.EqualFold(current, folder) {
			return errors.New("Cannot verify the imported distribution. No account was changed.")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := configure(distro, user, hash); err != nil {
			return err
		}
		return os.Remove(pending)
	})
	if err != nil || !installed {
		return err
	}
	return resume()
}

// WslRegisterDistribution has no destination or WSL version parameter.
// Import outside the package so uninstalling the launcher preserves the disk.
func importImage(folder, image string) error {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(system, "wsl.exe"), "--import", distro, folder, image, "--version", "2")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if err := cmd.Run(); err != nil {
		return errors.New("WSL could not import wei. Check that WSL 2 is installed and there is enough disk space.")
	}
	return nil
}

// Use only the sibling shipped in the optional Desktop package. Desktop
// performs its own local login, so no credentials cross the command line.
func desktopAction(exe string) func() error {
	path := filepath.Join(filepath.Dir(exe), "wei-desktop.exe")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil
	}
	return func() error {
		cmd := exec.Command(path)
		cmd.Dir = filepath.Dir(path)
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
}
