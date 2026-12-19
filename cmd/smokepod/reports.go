package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/peteretelej/smokepod/pkg/smokepod"
	"github.com/urfave/cli/v3"
)

func (x *exactRun) reportsCommand() *cli.Command {
	return &cli.Command{
		Name: "reports", Usage: "Validate reports against a suite and independent run selection",
		DisableSliceFlagSeparator: true,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "suite", Usage: "Trusted suite directory or JSON file", OnlyOnce: true},
			&cli.StringFlag{Name: "expected", Usage: "Expected runs JSON file", OnlyOnce: true},
			&cli.StringSliceFlag{Name: "report", Usage: "Check report path (repeatable)"},
			&cli.BoolFlag{Name: "json", Usage: "Print the reports and collection errors as JSON", OnlyOnce: true},
			summaryFlag(),
		},
		OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error { return err },
		Action: func(_ context.Context, cmd *cli.Command) error {
			if !x.active || cmd.NArg() != 0 {
				return fmt.Errorf("use smokepod reports --suite DIR --expected FILE --report FILE")
			}
			x.machine = cmd.Bool("json")
			if cmd.Bool("summary") && !x.machine {
				return fmt.Errorf("--summary requires --json")
			}
			x.opts.Suite = cmd.String("suite")
			var err error
			x.set, err = smokepod.ValidateReports(smokepod.ReportOptions{
				Suite: x.opts.Suite, Expected: cmd.String("expected"), Reports: cmd.StringSlice("report"),
			})
			return err
		},
	}
}

func renderReports(set smokepod.ReportSet) string {
	var out strings.Builder
	if len(set.Errors) != 0 {
		for _, err := range set.Errors {
			fmt.Fprintf(&out, "collection error %q\n", err)
		}
		return out.String()
	}
	for _, report := range set.Reports {
		fmt.Fprintf(&out, "%s/%s target %s\n", report.OS, report.Arch, report.Target.SHA256)
		x := exactRun{report: report}
		out.WriteString(x.render("check"))
	}
	return out.String()
}

func configurationOnly(issues []smokepod.ReportError) bool {
	return len(issues) > 0 && !slices.ContainsFunc(issues, func(e smokepod.ReportError) bool {
		return e.Stage != "configuration"
	})
}

// The composite retains the check status and report even if presentation fails.
func summaryCommand() *cli.Command {
	return &cli.Command{
		Name: "action-summary", Hidden: true, SkipFlagParsing: true,
		Action: func(_ context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) != 4 {
				return cli.Exit("invalid summary arguments", exitConfigError)
			}
			opts := smokepod.CheckOptions{Suite: args[1], Target: args[2]}
			r, err := smokepod.ReadCheckReport(args[0], opts)
			if err != nil {
				return cli.Exit("invalid check report", exitRuntimeError)
			}
			status := "0"
			switch {
			case configurationOnly(r.Errors):
				status = "2"
			case len(r.Errors) > 0:
				status = "3"
			case !r.Passed():
				status = "1"
			}
			if status != args[3] {
				return cli.Exit("check status and report disagree", exitRuntimeError)
			}
			view := newCheckView(r, opts)
			_, err = fmt.Fprint(os.Stdout, view.markdown(os.Getenv("SMOKEPOD_RERUN_COMMAND")))
			if err != nil || os.Stdout.Close() != nil {
				return cli.Exit("cannot write job summary", exitRuntimeError)
			}
			log := summaryLog([]checkView{view}, os.Getenv("SMOKEPOD_LOG_PREVIEWS") == "true", "job summary")
			if _, err := os.Stderr.WriteString(log); err != nil {
				return cli.Exit("cannot write check log", exitRuntimeError)
			}
			return nil
		},
	}
}
