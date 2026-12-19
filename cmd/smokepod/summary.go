package main

import (
	"fmt"
	"html"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

type comparison struct {
	smokepod.Difference
	preserve bool
}

type differenceGroup struct {
	diff  comparison
	cases []int
}

type checkView struct {
	report  smokepod.Report
	opts    smokepod.CheckOptions
	sources map[string]smokepod.CaseSource
	failed  int
	groups  []differenceGroup
}

func newCheckView(r smokepod.Report, opts smokepod.CheckOptions) checkView {
	v := checkView{report: r, opts: opts}
	// Error envelopes can contain incomplete, unverified observations.
	if len(r.Errors) != 0 {
		return v
	}
	// Include full digests, not just the potentially identical 128-byte previews.
	index := make(map[comparison]int)
	for i, result := range r.Results {
		if result.Status != "fail" {
			continue
		}
		v.failed++
		for _, d := range result.Differences {
			path, file := strings.CutPrefix(d.Field, "files/")
			key := comparison{d, file && r.Cases[i].Files[path].Implicit}
			n, ok := index[key]
			if !ok {
				n = len(v.groups)
				index[key] = n
				v.groups = append(v.groups, differenceGroup{diff: key})
			}
			v.groups[n].cases = append(v.groups[n].cases, i)
		}
	}
	if v.failed != 0 && opts.Suite != "" {
		v.sources = r.CaseSources(opts.Suite)
	}
	return v
}

func (v checkView) totals() string {
	r := v.report
	return fmt.Sprintf("%s/%s  %d selected, %d completed, %d passed, %d failed, %d incomplete",
		r.OS, r.Arch, len(r.Cases), len(r.Results), len(r.Results)-v.failed, v.failed, len(r.Cases)-len(r.Results))
}

func singleLine(s string) string {
	if len(s) > 1024 {
		s = strings.ToValidUTF8(s[:1024], "") + "..."
	}
	if printableHint(s) {
		return s
	}
	q := strconv.QuoteToASCII(s)
	return q[1 : len(q)-1]
}

func (v checkView) caseLabel(i int) string {
	r := v.report.Results[i]
	label := "fail " + r.ID
	if r.Variant != "" {
		label += " (" + r.Variant + ")"
	}
	if m := r.MCP; m != nil && len(m.Steps) > 0 && slices.ContainsFunc(r.Differences, func(d smokepod.Difference) bool {
		return strings.HasPrefix(d.Field, "steps/")
	}) {
		last := m.Steps[len(m.Steps)-1]
		label += fmt.Sprintf(" · step %d of %d · %s · %d unrun", last.Index, len(m.Steps)+m.Unrun, last.Name, m.Unrun)
	}
	if src, ok := v.sources[r.ID]; ok {
		label += fmt.Sprintf(" · %s:%d", singleLine(src.Path), src.Line)
	} else if v.opts.Suite != "" {
		label += " · " + singleLine(v.opts.Suite)
	}
	return label
}

func (v checkView) command(i int, previews bool) string {
	r := v.report.Results[i]
	if r.MCP != nil {
		return ""
	}
	name := singleLine(filepath.Base(v.opts.Target))
	if v.opts.Target == "" {
		name = "CLI"
	}
	src, ok := v.sources[r.ID]
	if !ok || !previews {
		return name
	}
	return name + " " + singleLine(fmt.Sprintf("%q", src.Args))
}

func rerunHint(opts smokepod.CheckOptions, id string) string {
	if len(opts.Suite)+len(opts.Target) > 4096 || opts.Suite == "" || opts.Target == "" || !printableHint(opts.Suite) || !printableHint(opts.Target) || !printableHint(id) {
		return ""
	}
	hint := "smokepod check --suite " + localQuote(opts.Suite) + " --target " + localQuote(opts.Target)
	if id != "" {
		hint += " --case " + localQuote(id)
	}
	return hint
}

func (v checkView) reruns(out *strings.Builder) {
	if len(v.groups) != 0 {
		id := v.report.Results[v.groups[0].cases[0]].ID
		if hint := rerunHint(v.opts, id); hint != "" {
			fmt.Fprintln(out, "Case rerun:", hint)
		}
	}
	if v.opts.Case == "" {
		if hint := rerunHint(v.opts, ""); hint != "" {
			fmt.Fprintln(out, "Suite rerun:", hint)
		}
	}
}

func comparisonValue(e smokepod.Evidence, previews bool) string {
	if e.Kind == "exit" {
		return e.Preview
	}
	if e.SHA256 == "" {
		return e.Kind
	}
	size := fmt.Sprintf("%s (%d bytes)", e.Kind, e.Bytes)
	if previews {
		return e.Preview + " " + size
	}
	return size
}

const (
	logGroups    = 5
	logBytes     = 32 << 10
	summaryBytes = 64 << 10
)

var logEscapes = strings.NewReplacer("::", "\\x3a\\x3a", "##[", "##\\x5b")

type summaryText struct {
	strings.Builder
	previews       bool
	log            bool
	shown, omitted int
}

func (s *summaryText) encode(line string) string {
	if s.log {
		return logEscapes.Replace(line)
	}
	return line
}

// Keep the first case and its comparison together. Count bytes after escaping
// workflow commands, leaving room for the omitted count and report pointer.
func (s *summaryText) differences(v checkView) {
	budget := summaryBytes
	if s.log {
		budget = logBytes
	}
	var previous []int
	for n, g := range v.groups {
		if s.omitted != 0 || s.Len() >= budget || s.log && s.shown == logGroups {
			s.omitted += len(v.groups) - n
			return
		}
		d := g.diff
		field := singleLine(d.Field)
		if d.preserve {
			field += " (preserve input)"
		}
		line := s.encode(fmt.Sprintf("  %s: expected %s, observed %s\n", field, comparisonValue(d.Expected, s.previews), comparisonValue(d.Actual, s.previews)))
		if d.Expected.SHA256 != "" && d.Expected.SHA256 != d.Actual.SHA256 && d.Expected.Preview == d.Actual.Preview {
			line += "  Previews match, but the full contents differ.\n"
			if !s.log && d.Expected.Bytes == d.Actual.Bytes {
				want, got := d.Expected.SHA256, d.Actual.SHA256
				if len(want) > 12 && len(got) > 12 && want[:12] != got[:12] {
					want, got = want[:12], got[:12]
				}
				line += fmt.Sprintf("  SHA-256: expected %s, observed %s\n", want, got)
			}
		}
		if !slices.Equal(previous, g.cases) {
			for j, i := range g.cases {
				label := v.caseLabel(i) + "\n"
				if cmd := v.command(i, s.previews); cmd != "" {
					label += "  command: " + cmd + "\n"
				}
				label = s.encode(label)
				if s.Len()+len(label)+len(line)+64 > budget {
					if j == 0 {
						s.omitted += len(v.groups) - n
						return
					}
					fmt.Fprintf(&s.Builder, "  %d more cases in this group\n", len(g.cases)-j)
					break
				}
				s.WriteString(label)
			}
			previous = g.cases
		}
		if s.Len()+len(line) > budget {
			s.omitted += len(v.groups) - n
			return
		}
		s.WriteString(line)
		s.shown++
	}
}

func (s *summaryText) omissions() {
	if s.omitted > 0 {
		fmt.Fprintf(&s.Builder, "%d more distinct differences\n", s.omitted)
	}
}

func errorStage(stage string) string {
	switch stage {
	case "configuration", "execution", "workspace", "cleanup", "report", "integrity", "run":
		return stage
	}
	return "run"
}

func summaryLog(views []checkView, previews bool, more string) string {
	out := summaryText{log: true, previews: previews}
	for i, v := range views {
		if issues := v.report.Errors; len(issues) != 0 {
			stage := "configuration"
			for _, issue := range issues {
				if issue.Stage != "configuration" {
					stage = errorStage(issue.Stage)
					break
				}
			}
			return fmt.Sprintf("Smokepod %s error. See the %s for details.\n", stage, more)
		}
		if len(views) > 1 {
			fmt.Fprintf(&out.Builder, "Report %d · target %.12s · plan %.12s\n", i+1, v.report.Target.SHA256, v.report.PlanDigest)
		}
		fmt.Fprintln(&out.Builder, "Smokepod", v.totals())
		out.differences(v)
	}
	out.omissions()
	if out.shown+out.omitted > 0 {
		fmt.Fprintf(&out.Builder, "See the %s for details.\n", more)
	}
	return out.String()
}

func (v checkView) markdown(projectCommand string) string {
	out := summaryText{previews: true}
	r := v.report
	if len(r.Errors) != 0 {
		for _, issue := range r.Errors {
			if issue.Case != nil {
				fmt.Fprintf(&out.Builder, "Reported case %s: ", singleLine(issue.Case.ID))
			}
			fmt.Fprintf(&out.Builder, "%s error: %s\n", errorStage(issue.Stage), singleLine(issue.Message))
			if out.Len() >= 32768 {
				break
			}
		}
	} else {
		fmt.Fprintln(&out.Builder, v.totals())
		if v.failed == 0 {
			out.WriteString("All selected cases passed\n")
		}
		out.differences(v)
		out.omissions()
	}
	v.reruns(&out.Builder)
	if projectCommand != "" && len(projectCommand) <= 1024 && printableHint(projectCommand) {
		fmt.Fprintln(&out.Builder, "Project command:", projectCommand)
	}
	if len(r.Errors) == 0 {
		fmt.Fprintf(&out.Builder, "Target SHA-256 %s\nSuite %s  Plan %s\n", r.Target.SHA256, r.SuiteDigest, r.PlanDigest)
	}
	escaped := strings.NewReplacer(":", "&#58;", "@", "&#64;", "\x60", "&#96;").Replace(html.EscapeString(out.String()))
	return "## Smokepod check\n\n<pre>\n" + escaped + "</pre>\n"
}

func (x *exactRun) shortSummary(code int) string {
	if x.set.Version == 0 {
		return summaryLog([]checkView{newCheckView(x.report, x.opts)}, false, "JSON report")
	}
	if len(x.set.Errors) != 0 {
		return fmt.Sprintf("Smokepod collection error (exit %d). See the JSON report for details.\n", code)
	}
	views := make([]checkView, 0, len(x.set.Reports))
	for _, r := range x.set.Reports {
		views = append(views, newCheckView(r, x.opts))
	}
	return summaryLog(views, false, "JSON report")
}
