//go:build linux

package observer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeJournalctl puts a journalctl script first on PATH. The script records
// its arguments, prints the given output, and then runs tail, so it either
// blocks like 'journalctl --follow' or exits.
func fakeJournalctl(t *testing.T, output string, block bool) (argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	outFile := filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(outFile, []byte(output), 0o644))
	tail := ""
	if block {
		tail = "exec sleep 60\n"
	}
	script := "#!/bin/sh\necho \"$@\" >> " + argsFile + "\ncat " + outFile + "\n" + tail
	require.NoError(t, os.WriteFile(filepath.Join(dir, "journalctl"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOST_ROOT", "/")
	return argsFile
}

func receive(t *testing.T, ch <-chan string, n int) []string {
	t.Helper()
	var got []string
	timeout := time.After(5 * time.Second)
	for len(got) < n {
		select {
		case m := <-ch:
			got = append(got, m)
		case <-timeout:
			t.Fatalf("received %d of %d messages: %q", len(got), n, got)
		}
	}
	return got
}

func TestJournalObserverFollowsHostJournalctl(t *testing.T) {
	argsFile := fakeJournalctl(t, strings.Join([]string{
		`{"SYSLOG_IDENTIFIER":"kubelet","MESSAGE":"  container create failed: boom  "}`,
		// journalctl encodes a MESSAGE that is not valid UTF-8 as byte values.
		`{"SYSLOG_IDENTIFIER":"kubelet","MESSAGE":[104,105,255]}`,
		// and a field that repeats as an array of its values.
		`{"SYSLOG_IDENTIFIER":"kubelet","MESSAGE":["first","second"]}`,
		`not json`,
		`{"SYSLOG_IDENTIFIER":"kubelet","MESSAGE":"Failed to start foo.service."}`,
	}, "\n")+"\n", true)

	obs := &journalObserver{serviceName: "kubelet"}
	ch := obs.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- obs.Init(ctx) }()

	assert.Equal(t, []string{
		"container create failed: boom",
		"hi\xff",
		"first",
		"Failed to start foo.service.",
	}, receive(t, ch, 4))

	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Init did not return after the context was cancelled")
	}

	args, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.Equal(t, "--follow --lines=0 --output=json --identifier=kubelet\n", string(args))
}

func TestJournalObserverRestartsJournalctl(t *testing.T) {
	restore := journalRestartDelay
	journalRestartDelay = 10 * time.Millisecond
	t.Cleanup(func() { journalRestartDelay = restore })

	argsFile := fakeJournalctl(t, `{"MESSAGE":"again"}`+"\n", false)

	obs := &journalObserver{serviceName: "systemd"}
	ch := obs.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = obs.Init(ctx) }()

	assert.Equal(t, []string{"again", "again"}, receive(t, ch, 2))
	args, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, strings.Count(string(args), "--identifier=systemd"), 2)
}

func TestJournalObserverWithoutJournalctl(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOST_ROOT", "/")

	// The deadline only matters if Init retries instead of returning.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	obs := &journalObserver{serviceName: "kubelet"}
	assert.ErrorIs(t, obs.Init(ctx), exec.ErrNotFound)
}
