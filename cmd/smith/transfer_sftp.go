package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/transfer"
)

func lookSFTP() (string, error) {
	p, err := exec.LookPath("sftp")
	if err != nil {
		return "", ops.New(ops.CategoryPrecondition, "sftp binary not found").WithRemediation("install the OpenSSH client; smith put and get drive its sftp in batch mode")
	}
	return p, nil
}

// sftp runs a batch through the injected runner or the real process.
func (a *app) sftp(ctx context.Context, argv []string, batch string, lim sftpLimits) ([]byte, []byte, error) {
	if a.sftpFn != nil {
		return a.sftpFn(ctx, argv, batch, lim)
	}
	return runSFTPProcess(ctx, argv, batch, lim)
}

// runSFTPProcess runs the system sftp with the batch on stdin. The child
// runs in the C locale so that its listings are locale-independent (month
// names in English, non-ASCII bytes as octal escapes, which the parser
// undoes). During a download it inherits a file size limit and no core
// dumps, and a monitor kills it when the staging directory outgrows the
// cap: sftp cannot enforce a total itself, and a symlink to an endless
// device inside the sandbox must not fill the host disk.
func runSFTPProcess(ctx context.Context, argv []string, batch string, lim sftpLimits) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader(batch)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if lim.OnLine != nil {
		cmd.Stdout = io.MultiWriter(&stdout, &lineWriter{fn: lim.OnLine})
	}
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	restore, err := lowerChildLimits(lim.MaxBytes)
	if err != nil {
		return nil, nil, err
	}
	startErr := cmd.Start()
	restore()
	if startErr != nil {
		return nil, nil, ops.Wrap(ops.CategoryBackend, startErr, "cannot start sftp: "+startErr.Error())
	}
	var hit atomic.Bool
	stop := make(chan struct{})
	done := make(chan struct{})
	if lim.WatchDir != "" && lim.MaxBytes > 0 {
		go func() {
			defer close(done)
			interval := 200 * time.Millisecond
			for {
				select {
				case <-stop:
					return
				case <-time.After(interval):
				}
				started := time.Now()
				n, _ := transfer.DirSize(lim.WatchDir)
				if n > lim.MaxBytes {
					hit.Store(true)
					_ = cmd.Process.Kill()
					return
				}
				// A very large tree makes each walk slow; back off so the
				// monitor never dominates the transfer.
				if took := time.Since(started); took*4 > interval {
					interval = took * 4
				}
			}
		}()
	} else {
		close(done)
	}
	waitErr := cmd.Wait()
	close(stop)
	<-done
	if hit.Load() || exitedOnFileSizeLimit(waitErr) {
		return stdout.Bytes(), stderr.Bytes(), errSizeCap
	}
	if waitErr != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), stderr.Bytes(), ops.Wrap(ops.CategoryTimeout, waitErr, "sftp was interrupted")
		}
		return stdout.Bytes(), stderr.Bytes(), ops.Wrap(ops.CategoryBackend, waitErr, "sftp failed: "+tail(stderr.String(), 6))
	}
	return stdout.Bytes(), stderr.Bytes(), nil
}

// lineWriter hands every complete line written to it to fn.
type lineWriter struct {
	fn  func(string)
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.fn(string(w.buf[:i]))
		w.buf = w.buf[i+1:]
	}
}

// lowerChildLimits lowers RLIMIT_FSIZE to maxBytes and RLIMIT_CORE to zero
// on this process so that the sftp child inherits them, and returns a
// function that restores the previous values once the child has started.
// Nothing is changed when maxBytes is zero.
func lowerChildLimits(maxBytes int64) (func(), error) {
	if maxBytes <= 0 {
		return func() {}, nil
	}
	var fsize, core syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &fsize); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot read the file size limit")
	}
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &core); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot read the core dump limit")
	}
	newFsize, newCore := fsize, core
	if uint64(maxBytes) < fsize.Cur {
		newFsize.Cur = uint64(maxBytes)
	}
	newCore.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &newFsize); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot lower the file size limit")
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &newCore); err != nil {
		_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &fsize)
		return nil, ops.Wrap(ops.CategoryInternal, err, "cannot lower the core dump limit")
	}
	return func() {
		_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &fsize)
		_ = syscall.Setrlimit(syscall.RLIMIT_CORE, &core)
	}, nil
}

// exitedOnFileSizeLimit reports whether the child died of SIGXFSZ, which is
// what RLIMIT_FSIZE does to a process that keeps writing.
func exitedOnFileSizeLimit(err error) bool {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return false
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	return ok && ws.Signaled() && ws.Signal() == syscall.SIGXFSZ
}

// tail returns the last n non-empty lines of s on one line.
func tail(s string, n int) string {
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if len(lines) == 0 {
		return "no output"
	}
	return strings.Join(lines, " | ")
}
