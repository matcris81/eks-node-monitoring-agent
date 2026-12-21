//go:build linux

package observer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/aws/eks-node-monitoring-agent/api/monitor/resource"
	"github.com/aws/eks-node-monitoring-agent/pkg/config"
	"github.com/aws/eks-node-monitoring-agent/pkg/osext"
	"sigs.k8s.io/controller-runtime/pkg/log"
)

func init() {
	RegisterObserverConstructor(resource.ResourceTypeJournal, func(rp []resource.Part) (Observer, error) {
		if l := len(rp); l != 1 {
			return nil, fmt.Errorf("part count must be 1, but was %d", l)
		}
		return &journalObserver{serviceName: string(rp[0])}, nil
	})
}

// journalRestartDelay is how long the observer waits before starting
// journalctl again after it exits. It is a variable so tests can shorten it.
var journalRestartDelay = 10 * time.Second

const (
	// journalMaxEntrySize bounds one JSON entry from journalctl. journald
	// splits log lines longer than 48 KiB by default, so this is ample.
	journalMaxEntrySize = 1 << 20
	// journalStderrSize bounds how much of journalctl's stderr is kept for
	// the error reported when it exits.
	journalStderrSize = 4 << 10
)

// journalObserver follows one syslog identifier in the host journal.
//
// It runs the host's journalctl through the host root, as the log collectors
// do, rather than reading journal files with a libsystemd bundled in the
// image. A bundled library can lag the host's journal format: AL2023's
// libsystemd has no zstd support and skips, without an error, the
// zstd-compressed files that journald writes on AL2027 and RHEL 10. The host's
// journalctl always reads the format of the host's own journald.
type journalObserver struct {
	BaseObserver
	serviceName string
}

func (o *journalObserver) Identifier() string {
	return "journal:" + o.serviceName
}

// Init follows the journal until ctx is done, starting journalctl again if it
// exits. It returns an error only if journalctl is not on the host.
func (o *journalObserver) Init(ctx context.Context) error {
	logger := log.FromContext(ctx)
	for {
		err := o.follow(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, exec.ErrNotFound) {
			return err
		}
		logger.Error(err, "journal follower stopped; restarting", "service", o.serviceName, "delay", journalRestartDelay)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(journalRestartDelay):
		}
	}
}

// follow runs journalctl until it exits or ctx is done, broadcasting the
// MESSAGE of each new entry. --lines=0 starts at the end of the journal, so
// only entries written after the start are read.
func (o *journalObserver) follow(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := osext.NewExec(config.HostRoot()).CommandContext(ctx, "journalctl",
		"--follow", "--lines=0", "--output=json", "--identifier="+o.serviceName)
	if cmd.Err != nil {
		return cmd.Err
	}
	stderr := &cappedWriter{max: journalStderrSize}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	logger := log.FromContext(ctx)
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64<<10), journalMaxEntrySize)
	for scanner.Scan() {
		message, err := journalMessage(scanner.Bytes())
		if err != nil {
			logger.Error(err, "failed to parse journal entry", "service", o.serviceName)
			continue
		}
		o.Broadcast(o.Identifier(), message)
	}
	scanErr := scanner.Err()
	// Stop journalctl if reading stopped first, for example on an oversized
	// entry, so Wait does not block.
	cancel()
	waitErr := cmd.Wait()
	switch {
	case scanErr != nil:
		return fmt.Errorf("failed to read journalctl output: %w", scanErr)
	case waitErr != nil:
		return fmt.Errorf("journalctl exited: %w: %s", waitErr, strings.TrimSpace(string(stderr.buf)))
	default:
		return errors.New("journalctl exited")
	}
}

// journalMessage returns the trimmed MESSAGE field of one journalctl JSON
// entry. journalctl encodes a field as a string, as an array of byte values
// when it is not valid UTF-8, or as an array of values when it repeats.
func journalMessage(entry []byte) (string, error) {
	var fields struct {
		Message json.RawMessage `json:"MESSAGE"`
	}
	if err := json.Unmarshal(entry, &fields); err != nil {
		return "", err
	}
	message, err := journalValue(fields.Message)
	return strings.TrimSpace(message), err
}

func journalValue(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var byteValues []int
	if err := json.Unmarshal(raw, &byteValues); err == nil {
		b := make([]byte, len(byteValues))
		for i, v := range byteValues {
			b[i] = byte(v)
		}
		return string(b), nil
	}
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err == nil && len(values) > 0 {
		return journalValue(values[0])
	}
	return "", fmt.Errorf("unsupported MESSAGE encoding: %.64s", raw)
}

// cappedWriter keeps the first max bytes written to it and drops the rest.
type cappedWriter struct {
	buf []byte
	max int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if room := w.max - len(w.buf); room > 0 {
		w.buf = append(w.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}
