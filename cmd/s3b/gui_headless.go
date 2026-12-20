//go:build s3b_headless

package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/MikkoP88/s3-bucket-browser/internal/cli"
	"github.com/MikkoP88/s3-bucket-browser/internal/tui"
	"github.com/MikkoP88/s3-bucket-browser/pkg/core/profile"
)

// runGUI launches the interactive terminal face. Headless Linux servers
// build with -tags s3b_headless to avoid GTK/WebKit dependencies — and
// the no-argument seat still gets a full browser: the TUI, which needs
// nothing beyond a terminal. A termination signal (SIGHUP, SIGTERM,
// SIGINT over a pipe) ends the session with the shell's 128+signo exit
// code and no error line — the terminal is restored and the face torn
// down before Run returns.
func runGUI(version string) error {
	store, err := profile.Load()
	if err != nil {
		return fmt.Errorf("loading sources: %w", err)
	}
	cli.Version = version
	app, err := tui.NewApp()
	if err != nil {
		return err
	}
	browser := tui.NewBrowser(app, store, version)
	app.SetRoot(browser)
	err = app.Run()
	browser.Close()
	if err != nil {
		var se *tui.SignalExit
		if errors.As(err, &se) {
			os.Exit(se.Code()) // the signal is the message
		}
		fmt.Fprintf(os.Stderr, "tui: %v\n", err)
		os.Exit(1)
	}
	return nil
}
