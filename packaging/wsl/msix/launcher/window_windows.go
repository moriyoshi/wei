package main

import (
	"context"
	_ "embed"
	"errors"
	"sync"

	"github.com/moriyoshi/go-winui/reactor"
	"golang.org/x/sys/windows"
)

//go:embed setup.xaml
var setupMarkup string

// WinUI owns the state below. Worker results return through the dispatcher.
func setupWindow(install installer) (bool, error) {
	ctx, cancel := context.WithCancel(context.Background())
	// Keep the single-instance mutex until an in-flight import finishes.
	// Closing the UI cancels later steps but never kills WSL mid-import.
	var worker sync.WaitGroup
	defer worker.Wait()
	defer cancel()
	var busy, installed bool
	var uiErr error
	err := reactor.Run(reactor.App{
		Title: "wei setup", XAML: setupMarkup,
		OnReady: func(c *reactor.Callback) error {
			w := c.Window
			w.SetErrorHandler(func(err error) { uiErr = err; cancel(); _ = w.Close() })
			if err := w.Resize(setupSize()); err != nil {
				return err
			}
			return nil
		},
		OnAction: func(c *reactor.Callback, action string) error {
			if action == "dismiss" {
				cancel()
				return c.Window.Close()
			}
			if action != "install" || busy || ctx.Err() != nil {
				return nil
			}
			name, err := c.Text("Username")
			if err != nil {
				return err
			}
			fields, ok := any(c.Window).(interface{ TakePassword(string) ([]byte, error) })
			if !ok {
				return errors.New("This launcher lacks PasswordBox support. Build with make msix-launcher.")
			}
			password, e1 := fields.TakePassword("Password")
			confirm, e2 := fields.TakePassword("Confirm")
			defer clear(confirm)
			if err := errors.Join(e1, e2); err != nil {
				clear(password)
				return err
			}
			if err := validateAccount(name, password, confirm); err != nil {
				clear(password)
				return errors.Join(c.SetText("Validation", err.Error()), c.SetVisible("Validation", true))
			}
			busy = true
			if err := errors.Join(c.SetVisible("Intro", false), c.SetVisible("Install", false), c.SetVisible("Waiting", true)); err != nil {
				clear(password)
				return err
			}
			w := c.Window
			worker.Go(func() {
				result := installAccount(ctx, install, name, password)
				if ctx.Err() != nil {
					return
				}
				_ = w.PostWithContext(func(next *reactor.Callback) error {
					if ctx.Err() != nil {
						return nil
					}
					if result != nil {
						return errors.Join(next.SetVisible("Waiting", false), next.SetText("Failure", result.Error()), next.SetVisible("Problem", true))
					}
					installed = true
					return next.Window.Close()
				})
			})
			return nil
		},
	})
	return installed, errors.Join(err, uiErr)
}

// AppWindow.Resize takes physical pixels. Leave room for the taskbar and
// keep the scroll viewer available for smaller screens and larger text.
func setupSize() (int, int) {
	user := windows.NewLazySystemDLL("user32.dll")
	dpi, _, _ := user.NewProc("GetDpiForSystem").Call()
	metrics := user.NewProc("GetSystemMetrics")
	width, _, _ := metrics.Call(16)  // SM_CXFULLSCREEN
	height, _, _ := metrics.Call(17) // SM_CYFULLSCREEN
	return min(int(width), 580*int(dpi)/96), min(int(height), 600*int(dpi)/96)
}
