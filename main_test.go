package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
)

func TestConfirmClose_NotExporting(t *testing.T) {
	c := &Card{}
	called := false
	allow := c.confirmClose(nil, func(mygo.MessageOptions) (mygo.MessageResult, error) {
		called = true
		return mygo.MessageResult{}, nil
	})
	if !allow {
		t.Fatal("expected close to be allowed when not exporting")
	}
	if called {
		t.Fatal("expected no warning dialog when not exporting")
	}
}

func TestConfirmClose_ContinueExport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Card{
		exportCancel: cancel,
		exportDone:   make(chan struct{}),
	}

	var gotOpts mygo.MessageOptions
	allow := c.confirmClose(nil, func(opts mygo.MessageOptions) (mygo.MessageResult, error) {
		gotOpts = opts
		return mygo.MessageResult{Button: 0}, nil
	})
	if allow {
		t.Fatal("expected close to be prevented when user chooses to continue export")
	}
	if ctx.Err() != nil {
		t.Fatal("expected export context to remain active")
	}
	if gotOpts.Type != mygo.MessageWarning {
		t.Fatalf("expected warning dialog, got %q", gotOpts.Type)
	}
	if len(gotOpts.Buttons) != 2 || gotOpts.DefaultButton != 0 || gotOpts.CancelButton != 0 {
		t.Fatalf("unexpected dialog buttons/defaults: %+v", gotOpts)
	}
}

func TestConfirmClose_AbortAndClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var cleanedUp atomic.Bool
	go func() {
		<-ctx.Done()
		cleanedUp.Store(true)
		close(done)
	}()

	c := &Card{
		exportCancel: cancel,
		exportDone:   done,
	}

	allow := c.confirmClose(nil, func(mygo.MessageOptions) (mygo.MessageResult, error) {
		return mygo.MessageResult{Button: 1}, nil
	})
	if !allow {
		t.Fatal("expected close to be allowed when user confirms abort")
	}
	if ctx.Err() == nil {
		t.Fatal("expected export to be canceled")
	}
	if !cleanedUp.Load() {
		t.Fatal("expected confirmClose to wait for export cleanup")
	}
}

func TestConfirmClose_ReentrantWhilePromptOpen(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Card{
		exportCancel: cancel,
		exportDone:   make(chan struct{}),
	}

	calls := 0
	allow := c.confirmClose(nil, func(mygo.MessageOptions) (mygo.MessageResult, error) {
		calls++
		// Simulate a second close attempt arriving while the dialog is open.
		if c.confirmClose(nil, func(mygo.MessageOptions) (mygo.MessageResult, error) {
			calls++
			return mygo.MessageResult{Button: 1}, nil
		}) {
			t.Error("expected reentrant close attempt to be prevented")
		}
		return mygo.MessageResult{Button: 0}, nil
	})
	if allow {
		t.Fatal("expected close to be prevented")
	}
	if calls != 1 {
		t.Fatalf("expected dialog to be shown once, got %d", calls)
	}
}

func TestConfirmClose_SessionEndingSkipsPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()
	c := &Card{
		exportCancel:  cancel,
		exportDone:    done,
		sessionEnding: true,
	}

	called := false
	allow := c.confirmClose(nil, func(mygo.MessageOptions) (mygo.MessageResult, error) {
		called = true
		return mygo.MessageResult{Button: 0}, nil
	})
	if !allow {
		t.Fatal("expected close to be allowed during session ending")
	}
	if called {
		t.Fatal("expected dialog to be skipped during session ending")
	}
	if ctx.Err() == nil {
		t.Fatal("expected export to be canceled during session ending")
	}
}

func TestConfirmClose_DialogErrorAllowsClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()
	c := &Card{
		exportCancel: cancel,
		exportDone:   done,
	}

	allow := c.confirmClose(nil, func(mygo.MessageOptions) (mygo.MessageResult, error) {
		return mygo.MessageResult{}, errors.New("dialog failed")
	})
	if !allow {
		t.Fatal("expected close to be allowed on dialog error")
	}
	if ctx.Err() == nil {
		t.Fatal("expected export to be canceled on dialog error")
	}
}

func TestConfirmClose_Importing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		close(done)
	}()
	c := &Card{importCancel: cancel, importDone: done}
	for _, button := range []int{0, 1} {
		var msg string
		allow := c.confirmClose(nil, func(o mygo.MessageOptions) (mygo.MessageResult, error) {
			msg = o.Message
			return mygo.MessageResult{Button: button}, nil
		})
		if !strings.Contains(msg, "导入") {
			t.Errorf("dialog says %q", msg)
		}
		if allow != (button == 1) || (ctx.Err() != nil) != (button == 1) {
			t.Errorf("button %d: allow %v, canceled %v", button, allow, ctx.Err() != nil)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, tc := range []struct {
		path, dir string
		want      bool
	}{
		{"/Volumes/SD_Card", "/Volumes/SD_Card", true},
		{"/Volumes/SD_Card/DCIM/DJI_001", "/Volumes/SD_Card", true},
		{"/Volumes/SD_Card 1/DCIM", "/Volumes/SD_Card", false},
		{"/Volumes/SD_Card2", "/Volumes/SD_Card", false},
		{"/Users/me/Movies", "/Volumes/SD_Card", false},
		{"", "/Volumes/SD_Card", false},
		{"/Volumes/..x/y", "/Volumes", true},
	} {
		if got := within(tc.path, tc.dir); got != tc.want {
			t.Errorf("within(%q, %q) = %v", tc.path, tc.dir, got)
		}
	}
}
