package smokepod

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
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
	defer func() {
		var firstError error
		for _, w := range work {
			if cleanupErr := w.cleanup(); cleanupErr != nil && firstError == nil {
				firstError = cleanupErr
			}
		}
		if firstError != nil {
			report.issue("cleanup", firstError, nil, nil)
			err = errors.Join(err, firstError)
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
		if stageErr != nil {
			key := c.key()
			report.issue("workspace", stageErr, &key, nil)
			return report, last, stageErr
		}
		work = append(work, w)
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
		cleanupErr := work[0].cleanup()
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
	}
	return
}

func observeCase(ctx context.Context, w *workspace, target executable, c resolvedCase, remaining *int64) (CheckResult, capture, error) {
	ctx, cancel := context.WithTimeout(ctx, caseTimeout)
	defer cancel()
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
	if verifyErr := w.verify(); verifyErr != nil {
		return result, got, errors.Join(err, verifyErr)
	}
	// Cleanup and safe evidence after cancellation have their own small budget.
	deadline := time.Now().Add(cleanupTimeout)
	for _, path := range slices.Sorted(maps.Keys(c.Files)) {
		if time.Now().After(deadline) {
			err = errors.Join(err, fmt.Errorf("file inspection timeout"))
			break
		}
		kind, data, fileErr := observeFile(w.root, path, min(maxReferenceBytes, max(0, *remaining)))
		if fileErr != nil {
			err = errors.Join(err, fmt.Errorf("files/%s: %w", path, fileErr))
			continue
		}
		*remaining -= int64(len(data))
		want := "file"
		if c.Files[path].Absent {
			want = "absent"
		}
		result.Files[path] = *result.compare("files/"+path, want, c.Expected[path], kind, data)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		result.Status = "pass"
		if len(result.Differences) > 0 {
			result.Status = "fail"
		}
	}
	return result, got, err
}
