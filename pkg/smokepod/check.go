package smokepod

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type CheckOptions struct {
	Suite  string
	Target string
	Case   string
}

// Check runs every selected case against one explicit executable. A
// completed mismatch has a nil error. Inspect Report.Passed for the grade.
func Check(ctx context.Context, opts CheckOptions) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	suite, err := resolveSuite(opts.Suite, runtime.GOOS, opts.Case)
	if err != nil {
		return InvalidCheck(err), &UsageError{err}
	}
	report, _, err := executeChecks(ctx, suite, opts.Target)
	return report, err
}

const maxReportBytes = 16 << 20

func executeChecks(ctx context.Context, suite *resolvedSuite, path string) (report Report, last capture, err error) {
	report = newReport()
	report.Inventory = suite.Inventory
	target, err := openExecutable(path, nil)
	if err != nil {
		err = fmt.Errorf("target %s: %w", suiteName(path), err)
		report.issue("configuration", err, nil, nil)
		return report, last, &UsageError{err}
	}
	report.Target = target.TargetIdentity
	work := make([]*workspace, 0, len(suite.Cases))
	var cleanupBy time.Time
	defer func() {
		if cleanupBy.IsZero() {
			cleanupBy = time.Now().Add(cleanupTimeout)
		}
		if cleanupErr := cleanupWorkspaces(work, cleanupBy); cleanupErr != nil {
			report.issue("cleanup", cleanupErr, nil, nil)
			err = joinCleanupError(err, cleanupErr)
		}
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
			report.issue("run", err, nil, nil)
		}
		if err == nil {
			if err = report.complete(); err != nil {
				report.issue("integrity", err, nil, nil)
			}
		}
	}()

	for _, c := range suite.Cases {
		if err = ctx.Err(); err != nil {
			report.issue("run", err, nil, nil)
			return
		}
		w, stageErr := prepareWorkspace(ctx, c)
		if w != nil {
			work = append(work, w)
		}
		if stageErr != nil {
			key := c.key()
			report.issue("workspace", stageErr, &key, nil)
			return report, last, stageErr
		}
		if !validArguments(w.executablePath(target), c.Args) {
			err = fmt.Errorf("arguments exceed the native command limit")
			key := c.key()
			report.issue("configuration", err, &key, nil)
			return report, last, &UsageError{err}
		}
	}
	header, err := json.Marshal(report)
	if err != nil {
		report.issue("report", err, nil, nil)
		return
	}
	budget := maxReportBytes - len(header) - 32768
	remaining := int64(maxObservedBytes)
	for _, c := range suite.Cases {
		key := c.key()
		if err = ctx.Err(); err != nil {
			report.issue("run", err, &key, nil)
			return
		}
		var result CheckResult
		result, last, err = observeCase(ctx, work[0], target, c, &remaining)
		cleanupBy = time.Now().Add(cleanupTimeout)
		cleanupErr := cleanupWorkspaces(work[:1], cleanupBy)
		work = work[1:]
		if cleanupErr != nil {
			report.issue("cleanup", cleanupErr, &key, nil)
		}
		encoded, encodeErr := json.Marshal(result)
		budget -= len(encoded) + 1
		if encodeErr != nil || budget < 0 {
			err = errors.Join(err, cleanupErr, encodeErr, fmt.Errorf("report byte limit exceeded or invalid evidence"))
			report.issue("report", err, &key, nil)
			return
		}
		if err != nil {
			report.issue("execution", err, &key, &result.Observation)
			err = errors.Join(err, cleanupErr)
			return
		}
		report.Results = append(report.Results, result)
		if cleanupErr != nil {
			return report, last, cleanupErr
		}
		cleanupBy = time.Time{}
	}
	return
}

func joinCleanupError(err, cleanupErr error) error {
	if cleanupErr == nil {
		return err
	}
	// Cleanup failure is a run error (exit 3) and takes precedence over an
	// earlier configuration error while preserving both diagnostics.
	if usage, ok := err.(*UsageError); ok {
		err = usage.Err
	}
	return errors.Join(err, cleanupErr)
}

func observeCase(ctx context.Context, w *workspace, target executable, c resolvedCase, remaining *int64) (CheckResult, capture, error) {
	ctx, cancel := context.WithTimeout(ctx, caseTimeout)
	defer cancel()
	if c.sequence != nil {
		session, err := observeMCP(ctx, w, target, c, remaining)
		return session.result, capture{}, err
	}
	got, err := w.run(ctx, target, c, remaining)
	result := CheckResult{CaseKey: c.key(), Differences: []Difference{}, Observation: Observation{
		Launch: got.launch, Exit: got.exit, Signal: got.signal, Files: make(map[string]Evidence),
	}}
	if got.launch == nil {
		return result, got, err
	}
	if got.exit != nil && *got.exit != c.Exit {
		result.Differences = append(result.Differences, Difference{"exit", Evidence{Kind: "exit", Preview: strconv.Itoa(c.Exit)}, Evidence{Kind: "exit", Preview: strconv.Itoa(*got.exit)}})
	}
	if got.stdout != nil {
		result.Stdout = result.compare("stdout", "bytes", c.Stdout, "bytes", got.stdout)
	}
	if got.stderr != nil {
		result.Stderr = result.compare("stderr", "bytes", c.Stderr, "bytes", got.stderr)
	}
	if !got.stopped {
		return result, got, err
	}
	err = result.finalFiles(ctx, w, c, remaining, err)
	return result, got, err
}

func (result *CheckResult) finalFiles(ctx context.Context, w *workspace, c resolvedCase, remaining *int64, err error) error {
	if verifyErr := w.verify(); verifyErr != nil {
		return errors.Join(err, verifyErr)
	}
	// Cleanup and safe evidence after cancellation have their own small budget.
	deadline := time.Now().Add(cleanupTimeout)
	err = errors.Join(err, result.checkFiles(w, deadline, remaining, "", c.Files, c.Expected, result.Files))
	return result.finish(ctx, deadline, err)
}

func (result *CheckResult) checkFiles(w *workspace, deadline time.Time, remaining *int64, prefix string, files map[string]FileRequirement, expected map[string][]byte, out map[string]Evidence) error {
	var err error
	inspect := func(root *os.Root, name, path string) error {
		if !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		kind, data, fileErr := observeFile(root, name, min(maxReferenceBytes, max(0, atomic.LoadInt64(remaining))))
		if fileErr != nil {
			err = errors.Join(err, fmt.Errorf("files/%s: %w", path, fileErr))
			return nil
		}
		if len(data) != 0 && atomic.AddInt64(remaining, -int64(len(data))) < 0 {
			return fmt.Errorf("files/%s: aggregate byte limit exceeded", path)
		}
		want := "file"
		if files[path].Absent {
			want = "absent"
		}
		out[path] = *result.compare(prefix+"files/"+path, want, expected[path], kind, data)
		return nil
	}
	paths := slices.Sorted(maps.Keys(files))
	for len(paths) > 0 {
		if !time.Now().Before(deadline) {
			return errors.Join(err, context.DeadlineExceeded)
		}
		dir, _ := path.Split(paths[0])
		n := 1
		if result.MCP == nil && dir != "" {
			for n < len(paths) && strings.HasPrefix(paths[n], dir) {
				n++
			}
		}
		if n == 1 {
			dir = ""
		}
		var stop error
		parentErr := inspectParent(w.root, dir, func(root *os.Root, rest string) {
			for _, p := range paths[:n] {
				if stop = inspect(root, rest+p[len(dir):], p); stop != nil {
					return
				}
			}
		})
		if parentErr != nil {
			err = errors.Join(err, fmt.Errorf("files/%s: %w", dir, parentErr))
		}
		if stop != nil {
			return errors.Join(err, stop)
		}
		paths = paths[n:]
	}
	return err
}

func (r *CheckResult) finish(ctx context.Context, inspectionDeadline time.Time, err error) error {
	if !time.Now().Before(inspectionDeadline) {
		return errors.Join(err, fmt.Errorf("file inspection timeout: %w", context.DeadlineExceeded))
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.Status = "pass"
	if len(r.Differences) > 0 {
		r.Status = "fail"
	}
	return nil
}
