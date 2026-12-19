package smokepod

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

const (
	runTimeout       = 2 * time.Minute
	caseTimeout      = 10 * time.Second
	cleanupTimeout   = 2 * time.Second
	maxStreamBytes   = 8 << 20
	maxObservedBytes = 64 << 20
)

type pipes struct {
	parent, child [3]*os.File
}

func closePipes(ends [3]*os.File) error {
	var err error
	for _, f := range ends {
		if f != nil {
			err = errors.Join(err, f.Close())
		}
	}
	return err
}

func (w *workspace) start(ctx context.Context, target, staged executable, args []string) (*ownedProcess, *pipes, error) {
	var io pipes
	for i := range io.child {
		r, write, err := os.Pipe()
		if err != nil {
			return nil, nil, errors.Join(err, closePipes(io.parent), closePipes(io.child))
		}
		if i == 0 {
			io.child[i], io.parent[i] = r, write
		} else {
			io.parent[i], io.child[i] = r, write
		}
	}
	attr := &os.ProcAttr{Dir: w.dir, Env: w.environment(), Files: io.child[:]}
	if err := ctx.Err(); err != nil {
		return nil, nil, errors.Join(err, closePipes(io.parent), closePipes(io.child))
	}
	p, err := launchOwned(staged.Path, args, attr)
	err = errors.Join(err, closePipes(io.child))
	if p == nil {
		return nil, nil, errors.Join(err, closePipes(io.parent))
	}
	return p, &io, errors.Join(err, staged.verify(nil), target.verify(nil))
}

func (p *ownedProcess) wait(ctx context.Context) error {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		done, err := p.exited()
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}
}

type capture struct {
	launch         *Launch
	stopped        bool
	exit           *int
	signal         string
	stdout, stderr []byte
}

func (w *workspace) run(ctx context.Context, target executable, c resolvedCase, remaining *int64) (capture, error) {
	var got capture
	staged, err := w.stage(target, c)
	if err != nil {
		return got, fmt.Errorf("stage executable: %w", err)
	}
	proc, streams, err := w.start(ctx, target, staged, c.Args)
	if proc == nil {
		return got, fmt.Errorf("launch: %w", err)
	}
	got.launch = &Launch{TargetIdentity: staged.TargetIdentity, PID: proc.pid}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan error, 3)
	go func() {
		f := streams.parent[0]
		var err error
		if len(c.Stdin) != 0 {
			_, err = f.Write(c.Stdin)
			if isClosedPipe(err) {
				err = nil
			}
		}
		if err = errors.Join(err, f.Close()); err != nil {
			err = fmt.Errorf("stdin: %w", err)
			cancel(err)
		}
		done <- err
	}()
	read := func(name string, f *os.File, out *[]byte) {
		b, err := io.ReadAll(io.LimitReader(f, min(*remaining, maxStreamBytes)+1))
		if err == nil && int64(len(b)) > min(*remaining, maxStreamBytes) {
			err = fmt.Errorf("byte limit exceeded")
		}
		if err == nil {
			*out = b
		} else {
			err = fmt.Errorf("%s: %w", name, err)
			cancel(err)
		}
		done <- err
	}
	go read("stdout", streams.parent[1], &got.stdout)
	go read("stderr", streams.parent[2], &got.stderr)
	if err == nil {
		err = proc.wait(ctx)
	}
	var cleanup error
	got.exit, got.signal, cleanup = proc.finish(time.Now().Add(cleanupTimeout))
	got.stopped = cleanup == nil
	if cleanup != nil {
		err = errors.Join(err, fmt.Errorf("teardown: %w", cleanup))
	}
	if got.signal != "" {
		err = errors.Join(err, fmt.Errorf("signal: %s", got.signal))
	}
	timer := time.NewTimer(cleanupTimeout)
	defer timer.Stop()
	for i := 0; i < 3; {
		select {
		case result := <-done:
			if result != nil && !errors.Is(err, result) {
				err = errors.Join(err, result)
			}
			i++
		case <-timer.C:
			err = errors.Join(err, fmt.Errorf("pipe drain timeout"), closePipes(streams.parent))
		}
	}
	for _, f := range streams.parent[1:] {
		if closeErr := f.Close(); !errors.Is(closeErr, os.ErrClosed) {
			err = errors.Join(err, closeErr)
		}
	}
	*remaining -= int64(len(got.stdout) + len(got.stderr))
	if *remaining < 0 {
		err = errors.Join(err, fmt.Errorf("aggregate byte limit exceeded"))
	}
	if err == nil {
		err = ctx.Err()
	}
	return got, err
}
