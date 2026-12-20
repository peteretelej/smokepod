package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/peteretelej/smokepod/pkg/smokepod"
	"github.com/urfave/cli/v3"
)

type exactRun struct {
	active  bool
	machine bool
	args    []string
	opts    smokepod.CheckOptions
	out     string
	report  smokepod.Report
	set     smokepod.ReportSet
}

func summaryFlag() cli.Flag {
	return &cli.BoolFlag{Name: "summary", Usage: "With --json, also print a short summary to stderr", OnlyOnce: true}
}

func (x *exactRun) command(name string) *cli.Command {
	cmd := &cli.Command{
		Name: name, Usage: "Check literal commands or MCP sessions against a native executable",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "suite", Usage: "Suite directory or JSON file", OnlyOnce: true},
			&cli.StringFlag{Name: "target", Usage: "Explicit executable path", OnlyOnce: true},
			&cli.StringFlag{Name: "case", Usage: "Exact case ID", OnlyOnce: true},
			&cli.BoolFlag{Name: "json", Usage: "Print a versioned JSON report", OnlyOnce: true},
		},
		OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error { return err },
		Action:       x.action,
	}
	if name == "draft" {
		cmd.Usage = "Record one literal command in a new directory"
		cmd.ArgsUsage = "--target PATH --case ID --out DIR (--suite PATH | -- [arguments...])"
		cmd.Flags = append(cmd.Flags, &cli.StringFlag{Name: "out", Usage: "Fresh destination outside the suite", OnlyOnce: true})
	} else {
		cmd.Flags = append(cmd.Flags, summaryFlag())
	}
	return cmd
}

func (x *exactRun) action(ctx context.Context, cmd *cli.Command) error {
	x.machine = cmd.Bool("json")
	if cmd.Name == "check" && cmd.Bool("summary") && !x.machine {
		return fmt.Errorf("--summary requires --json")
	}
	if !x.active {
		return fmt.Errorf("use smokepod %s directly", cmd.Name)
	}
	if cmd.NArg() != 0 {
		return fmt.Errorf("unexpected arguments (use -- for literal draft arguments)")
	}
	if cmd.IsSet("case") && cmd.String("case") == "" {
		return fmt.Errorf("--case must not be empty")
	}
	if cmd.IsSet("suite") && cmd.String("suite") == "" {
		return fmt.Errorf("--suite must not be empty")
	}
	x.opts = smokepod.CheckOptions{Suite: cmd.String("suite"), Target: cmd.String("target"), Case: cmd.String("case")}
	var err error
	if cmd.Name == "draft" {
		x.out = cmd.String("out")
		x.report, err = smokepod.Draft(ctx, smokepod.DraftOptions{Suite: x.opts.Suite, Target: x.opts.Target, Case: x.opts.Case, Out: x.out, Args: x.args})
	} else {
		x.report, err = smokepod.Check(ctx, x.opts)
	}
	return err
}

// Own the output boundary even when flag parsing or help stops urfave
// before Action. Keep literal draft arguments out of flag parsing entirely.
func (x *exactRun) run(root *cli.Command, args []string) int {
	x.active = true
	// Divert SIGPIPE separately so an early-closing target stdin never cancels
	// the run, while a broken report stdout still returns EPIPE (exit 3) without
	// leaking SIG_IGN to target executables.
	sigpipe := make(chan os.Signal, 1)
	signal.Notify(sigpipe, syscall.SIGPIPE)
	defer signal.Stop(sigpipe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[1] == "draft" {
		if i := draftSeparator(root.Command("draft"), args[2:]); i >= 0 {
			i += 2
			x.args = args[i+1:]
			args = args[:i]
		}
	}
	var help bytes.Buffer
	root.Writer = &help
	root.ErrWriter = &help
	root.ExitErrHandler = func(context.Context, *cli.Command, error) {}
	err := root.Run(ctx, args)
	// The child is gone. Restore termination during a blocked write, while
	// keeping SIGPIPE diverted so a broken output channel returns code 3.
	signal.Reset(os.Interrupt, syscall.SIGTERM)
	if ctx.Err() != nil {
		timer := time.AfterFunc(2*time.Second, func() { os.Exit(exitRuntimeError) })
		defer timer.Stop()
	}
	code := exitSuccess
	if x.report.Version == 0 && x.set.Version == 0 {
		cmd := root.Command(args[1])
		x.machine = cmd.Bool("json") || earlyBool(cmd, args[2:], "json")
		if err == nil && !x.machine && help.Len() != 0 {
			return writeCheck(help.Bytes(), exitSuccess)
		}
		if err == nil {
			err = fmt.Errorf("provide the %s flags without --help", args[1])
		}
		if args[1] == "reports" {
			x.set = smokepod.ReportSet{Version: 1, Errors: []string{err.Error()}}
		} else {
			x.report = smokepod.InvalidCheck(err)
		}
		code = exitConfigError
	} else if err != nil {
		code = exitRuntimeError
		var usage *smokepod.UsageError
		if errors.As(err, &usage) && (args[1] == "reports" || configurationOnly(x.report.Errors)) {
			code = exitConfigError
		}
	} else if args[1] == "check" && !x.report.Passed() || args[1] == "reports" && !x.set.Passed() {
		code = exitTestFailure
	}
	if args[1] == "reports" && !x.machine {
		return writeCheck([]byte(renderReports(x.set)), code)
	}
	if x.machine {
		var output any = x.report
		if args[1] == "reports" {
			output = x.set
		}
		data, err := json.Marshal(output, json.Deterministic(true))
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot encode report:", err)
			return exitRuntimeError
		}
		if writeCheck(append(data, '\n'), exitSuccess) != exitSuccess {
			return exitRuntimeError
		}
		cmd := root.Command(args[1])
		if args[1] != "draft" && (cmd.Bool("summary") || code == exitConfigError && earlyBool(cmd, args[2:], "summary")) {
			_, err := os.Stderr.WriteString(x.shortSummary(code))
			if errors.Join(err, os.Stderr.Close()) != nil {
				return exitRuntimeError
			}
		}
		return code
	}
	return writeCheck([]byte(x.render(args[1])), code)
}

// Skip separate values of draft's string flags so a value of "--" does not
// prematurely end flag parsing before the literal-argument separator.
func draftSeparator(cmd *cli.Command, args []string) int {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			return i
		}
		arg, flag := strings.CutPrefix(args[i], "-")
		if !flag || arg == "" {
			continue
		}
		name, _, assigned := strings.Cut(strings.TrimPrefix(arg, "-"), "=")
		if _, ok := cmd.Value(name).(string); ok && !assigned {
			i++
		}
	}
	return -1
}

// A parse error can stop urfave before a later output flag. Skip values
// consumed by string flags, even if the value looks like another flag.
func earlyBool(cmd *cli.Command, args []string, flagName string) bool {
	for i := 0; i < len(args); i++ {
		arg, flag := strings.CutPrefix(strings.TrimSpace(args[i]), "-")
		if !flag {
			continue
		}
		if arg == "-" {
			break
		}
		name, value, assigned := strings.Cut(strings.TrimPrefix(arg, "-"), "=")
		if name == flagName {
			enabled, err := strconv.ParseBool(value)
			if enabled || err != nil && (flagName == "json" || !assigned) {
				return true
			}
		} else if _, ok := cmd.Value(name).(string); (ok || cmd.Name == "reports" && name == "report") && !assigned {
			i++
		}
	}
	return false
}

func writeCheck(data []byte, code int) int {
	_, err := os.Stdout.Write(data)
	if err = errors.Join(err, os.Stdout.Close()); err != nil {
		fmt.Fprintln(os.Stderr, "cannot write report:", err)
		return exitRuntimeError
	}
	return code
}

func localQuote(s string) string {
	escape := "'\\''"
	if runtime.GOOS == "windows" {
		escape = "''"
	}
	return "'" + strings.ReplaceAll(s, "'", escape) + "'"
}

func printableHint(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func describe(e smokepod.Evidence) string {
	if e.Kind == "exit" {
		return e.Preview
	}
	if e.SHA256 == "" {
		return e.Kind
	}
	return fmt.Sprintf("%s %s (%d bytes, sha256 %s)", e.Kind, e.Preview, e.Bytes, e.SHA256)
}

func (x *exactRun) render(command string) string {
	var out strings.Builder
	var v checkView
	complete := command == "check" && len(x.report.Errors) == 0
	if complete {
		v = newCheckView(x.report, x.opts)
		fmt.Fprintln(&out, v.totals())
	}
	for _, problem := range x.report.Errors {
		if problem.Case != nil {
			fmt.Fprintf(&out, "%s ", problem.Case.ID)
		}
		fmt.Fprintf(&out, "%s error %q\n", problem.Stage, problem.Message)
	}
	for i, result := range x.report.Results {
		if complete && result.Status == "fail" {
			fmt.Fprintln(&out, v.caseLabel(i))
		} else if command == "check" {
			fmt.Fprintf(&out, "%s %s\n", result.Status, result.ID)
		} else {
			fmt.Fprintf(&out, "observed %s, exit %d\n", result.ID, *result.Exit)
		}
		for _, d := range result.Differences {
			prefix := ""
			if command == "draft" && strings.HasPrefix(d.Field, "files/") {
				prefix = "file effect (not accepted) "
			}
			field := d.Field
			if result.MCP != nil {
				quoted := strconv.QuoteToASCII(field)
				field = quoted[1 : len(quoted)-1]
			}
			fmt.Fprintf(&out, "  %s%s expected %s, observed %s\n", prefix, field, describe(d.Expected), describe(d.Actual))
		}
		if m := result.MCP; !complete && m != nil && m.Unrun != 0 {
			fmt.Fprintf(&out, "  stopped after step %d, %d unrun\n", len(m.Steps), m.Unrun)
		}
	}
	if v.failed != 0 {
		v.reruns(&out)
	} else if command == "check" && !complete {
		if hint := rerunHint(x.opts, x.opts.Case); hint != "" {
			fmt.Fprintln(&out, "rerun:", hint)
		}
	}
	if command == "draft" && len(x.report.Errors) == 0 {
		fmt.Fprintf(&out, "wrote editable draft in %q\n", x.out)
	}
	return out.String()
}
