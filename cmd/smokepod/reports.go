package main

import (
	"context"
	"fmt"
	"html"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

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
		},
		OnUsageError: func(_ context.Context, _ *cli.Command, err error, _ bool) error { return err },
		Action: func(_ context.Context, cmd *cli.Command) error {
			if !x.active || cmd.NArg() != 0 {
				return fmt.Errorf("use smokepod reports --suite DIR --expected FILE --report FILE")
			}
			x.machine = cmd.Bool("json")
			var err error
			x.set, err = smokepod.ValidateReports(smokepod.ReportOptions{
				Suite: cmd.String("suite"), Expected: cmd.String("expected"), Reports: cmd.StringSlice("report"),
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
			_, err = fmt.Fprint(os.Stdout, actionSummary(r, opts))
			if err != nil || os.Stdout.Close() != nil {
				return cli.Exit("cannot write job summary", exitRuntimeError)
			}
			return nil
		},
	}
}

func actionSummary(r smokepod.Report, opts smokepod.CheckOptions) string {
	var out strings.Builder
	out.WriteString("## Smokepod check\n\n<pre>\n")
	add := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		var escaped strings.Builder
		for _, ch := range line {
			switch {
			case ch == ':' || ch == '`' || ch == '@':
				fmt.Fprintf(&escaped, "&#%d;", ch)
			case !unicode.IsPrint(ch):
				quoted := strconv.QuoteRuneToASCII(ch)
				escaped.WriteString(quoted[1 : len(quoted)-1])
			default:
				escaped.WriteString(html.EscapeString(string(ch)))
			}
			if escaped.Len() > 4096 {
				escaped.WriteString("...")
				break
			}
		}
		out.WriteString(escaped.String())
		out.WriteByte('\n')
	}
	add("%s/%s  %d completed", r.OS, r.Arch, len(r.Results))
	add("Target SHA-256 %s", r.Target.SHA256)
	add("Suite %s  Plan %s", r.SuiteDigest, r.PlanDigest)
	add("Rerun locally with smokepod check --suite %s --target %s", localQuote(opts.Suite), localQuote(opts.Target))
	for _, issue := range r.Errors {
		id := ""
		if issue.Case != nil {
			id = issue.Case.ID
		}
		add("%s %s error %s", id, issue.Stage, issue.Message)
		if out.Len() >= 32768 {
			break
		}
	}
	if r.Passed() {
		add("All selected cases passed")
	}
	for _, result := range r.Results {
		if result.Status != "fail" {
			continue
		}
		add("fail %s %s", result.ID, result.Variant)
		for _, d := range result.Differences {
			add("%s expected %s, observed %s", d.Field, describe(d.Expected), describe(d.Actual))
			if out.Len() >= 65536 {
				out.WriteString("See the full report for remaining details.\n</pre>\n")
				return out.String()
			}
		}
	}
	out.WriteString("</pre>\n")
	return out.String()
}
