package jedi

import (
	"context"
	"os/exec"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestStopAndTimeoutWhileReadingDoNotRace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	// 1. Stop() while Ask() is blocked waiting on stdout must not race cmd.Wait() against ReadBytes.
	c, err := startCmd(exec.Command("sh", "-c", `printf '{"version":"0.19"}\n'; exec sleep 60`))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var out any
		_ = c.Ask(context.Background(), Question{Do: "hover", Src: "x = 1\n", Line: 1}, &out)
	}()
	time.Sleep(20 * time.Millisecond)
	c.Stop()
	wg.Wait()
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("jedi child process was not reaped after Stop")
	}

	// 2. tooLong timeout while Startup receive() is blocked must reap cleanly without racing.
	prev := tooLong
	tooLong = 40 * time.Millisecond
	defer func() { tooLong = prev }()

	hung, err := startCmd(exec.Command("sh", "-c", "exec sleep 60"))
	if err != nil {
		t.Fatal(err)
	}
	if err := hung.Wait(); err == nil {
		t.Fatal("expected timeout error from hung startup")
	}
	select {
	case <-hung.done:
	case <-time.After(2 * time.Second):
		t.Fatal("hung startup process was not reaped")
	}
}
