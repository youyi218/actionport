package main

import (
	"context"
	"errors"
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
