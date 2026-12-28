package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
)

// This file holds what TestGovulncheck in lint_test.go is made of: running the
// scanner, telling a complete scan from a broken one, and deciding from the
// findings. The scan is passed in as a function, so the tests below check all but
// runGovulncheck on made-up output, without the network.

// govulncheckVersion is pinned rather than @latest: CI runs with
// GOTOOLCHAIN=local, so a release that needs a newer Go than go.mod's can't
// start there. v1.11.0 needs Go 1.26.0. Before raising it, check that the new
// release's go directive is no higher than ours, and that it still sends the
// message in govulncheckScanning.
const govulncheckVersion = "v1.11.0"

// govulncheckScanning is the progress message the scanner sends once it has
// fetched the vulnerability data. A scan that failed before that never sends it.
const govulncheckScanning = "Checking the code against the vulnerabilities..."

// scanLimits bounds the attempts to get a complete scan. A scan takes well under
// half a minute, so the limit for one attempt covers a slow scan, and a hung
// attempt still leaves time for another.
type scanLimits struct {
	attempts int           // attempts at most
	each     time.Duration // for one attempt
	total    time.Duration // for all attempts and pauses together
	pause    time.Duration // between two attempts
}

var govulncheckLimits = scanLimits{
	attempts: 3,
	each:     time.Minute,
	total:    2 * time.Minute,
	pause:    5 * time.Second,
}

// scanOutput is what one attempt left behind. stderr is kept apart from stdout
// because only stdout is meant to be JSON.
type scanOutput struct {
	stdout, stderr []byte
	err            error
}

// vulnScan is a complete scan.
type vulnScan struct {
	scanner   string // version of the scanner that ran
	goVersion string // Go version whose standard library was checked
	findings  []vulnFinding
}

// The types below are the parts of govulncheck's JSON output read here.

type vulnMessage struct {
	Config *struct {
		ScannerVersion string `json:"scanner_version"`
		GoVersion      string `json:"go_version"`
		ScanLevel      string `json:"scan_level"`
		ScanMode       string `json:"scan_mode"`
	} `json:"config"`
	Progress *struct {
		Message string `json:"message"`
	} `json:"progress"`
	OSV     *struct{}    `json:"osv"`
	Finding *vulnFinding `json:"finding"`
}

type vulnFinding struct {
	OSV          string      `json:"osv"`
	FixedVersion string      `json:"fixed_version"` // empty when no fix is known
	Trace        []vulnFrame `json:"trace"`         // vulnerable symbol first
}

type vulnFrame struct {
	Module   string `json:"module"` // "stdlib" for the standard library
	Version  string `json:"version"`
	Package  string `json:"package"`
	Function string `json:"function"`
	Receiver string `json:"receiver"` // type of a method, such as "*Client"
}

// runGovulncheck makes one attempt at a scan of this module. It installs the
// scanner into bin and then runs it, instead of using go run, so that the time
// limit in ctx stops the scanner itself and not only the go command around it.
func runGovulncheck(ctx context.Context, bin string) scanOutput {
	run := func(name string, args ...string) scanOutput {
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), "GOBIN="+bin)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		// A child that outlives the command keeps the pipes open. Wait
		// at most five seconds for it.
		cmd.WaitDelay = 5 * time.Second
		err := cmd.Run()
		if err != nil {
			err = fmt.Errorf("%s: %w", strings.Join(append([]string{filepath.Base(name)}, args...), " "), err)
		}
		return scanOutput{stdout.Bytes(), stderr.Bytes(), err}
	}
	if out := run("go", "install", "golang.org/x/vuln/cmd/govulncheck@"+govulncheckVersion); out.err != nil {
		return out
	}
	return run(filepath.Join(bin, "govulncheck"), "-format=json", "./...")
}

// checkVulns runs scan until one is complete and decides from its findings. It
// returns what to log when there's nothing to fix, and an error when there is or
// when no attempt got a complete scan. goMod is the content of go.mod.
//
// Only a scan that didn't come about is tried again. A complete one is final,
// whatever it found.
func checkVulns(scan func(context.Context) scanOutput, limits scanLimits, goMod []byte) (string, error) {
	start := time.Now()
	result, err := completeScan(scan, limits)
	if err != nil {
		return "", err
	}
	took := time.Since(start).Round(100 * time.Millisecond)

	toFix, waiting, err := judgeFindings(result.findings, goMod)
	if err != nil {
		return "", err
	}
	if len(toFix) > 0 {
		return "", fmt.Errorf("govulncheck %s found vulnerabilities that have to be fixed:\n  %s\n\n"+
			"What to do: upgrade each named module to its fixed version, in a change of its own.\n"+
			"For stdlib, raise the go line in go.mod to the fixed version, written without the v.\n"+
			"Where no fixed version is known, stop calling the affected code.\n"+
			"To see where it is called: go run golang.org/x/vuln/cmd/govulncheck@%s ./...",
			result.scanner, strings.Join(toFix, "\n  "), govulncheckVersion)
	}

	// Findings in modules whose affected code isn't called are left out here on
	// purpose. This log is public, and nobody has to act on them. The start time
	// is there because a local go test can print an earlier pass again from its
	// cache, even after the code changed. With -count=1 it always scans, which is
	// how the Lint Tests job runs it.
	msg := fmt.Sprintf("govulncheck %s: scan complete, nothing that has to be fixed (%s, started %s, took %s)",
		result.scanner, result.goVersion, start.UTC().Format("2006-01-02 15:04 UTC"), took)
	if len(waiting) > 0 {
		// The scanner names the first fix after the Go version that ran. With a
		// newer Go than go.mod's, an older minor version may have one too.
		msg += fmt.Sprintf("\nstandard library vulnerabilities left alone, because the first fix after %s needs a newer Go minor version than go.mod's:\n  %s",
			result.goVersion, strings.Join(waiting, "\n  "))
	}
	return msg, nil
}

// completeScan returns the first complete scan within the limits, or an error
// that says for every attempt why it failed.
func completeScan(scan func(context.Context) scanOutput, limits scanLimits) (*vulnScan, error) {
	all, cancel := context.WithTimeout(context.Background(), limits.total)
	defer cancel()

	var failed []string
	for n := 1; ; n++ {
		one, cancel := context.WithTimeout(all, limits.each)
		out := scan(one)
		timedOut := one.Err() != nil
		cancel()

		result, err := parseScan(out)
		if err == nil {
			return result, nil
		}
		if timedOut {
			err = fmt.Errorf("stopped at the time limit: %w", err)
		}
		failed = append(failed, fmt.Sprintf("attempt %d: %v", n, err))

		if n < limits.attempts {
			select {
			case <-time.After(limits.pause):
			case <-all.Done():
			}
		}
		if n >= limits.attempts || all.Err() != nil {
			return nil, fmt.Errorf("govulncheck %s didn't complete a scan, so nothing is known about vulnerabilities:\n%s\n\n"+
				"What to do: if the network was at fault, run the test again. It needs the Go module proxy and vuln.go.dev.\n"+
				"Otherwise fix the error shown above.",
				govulncheckVersion, strings.Join(failed, "\n"))
		}
	}
}

// releasedGo matches versions such as go1.26.12 and go1.27rc1. A toolchain built
// with an experiment has a name such as go1.26.12-X:name, which the scanner can't
// read either.
var releasedGo = regexp.MustCompile(`^go1\.\d+(\.\d+|(beta|rc)\d+)?$`)

// parseScan reads the scanner's JSON output and returns an error unless it
// comes from a complete scan. The output has no end marker, so that takes all of
// these:
//
//   - The scanner exited 0. With -format=json it does so whatever it found, so
//     this says nothing about findings. It catches a crash late in the scan,
//     when the output so far looks complete.
//   - The output parses to its end and says that calls were analyzed.
//   - It names a released Go version. The scanner checks the standard library
//     against that, and skips it without a word for a custom or devel build.
//   - govulncheckScanning was sent, so the vulnerability data was fetched.
//   - The data had at least one entry. The scanner sends the entries of every
//     module in use, the standard library included, whether or not the version
//     in use is affected. So a clean module has them too, and none at all means
//     an empty database.
func parseScan(out scanOutput) (*vulnScan, error) {
	incomplete := func(format string, args ...any) error {
		return fmt.Errorf("%w\n%s", fmt.Errorf(format, args...), shorten(out.stderr))
	}
	if out.err != nil {
		return nil, incomplete("%w", out.err)
	}

	var result *vulnScan
	var findings []vulnFinding
	var scanning, entries bool
	for dec := json.NewDecoder(bytes.NewReader(out.stdout)); ; {
		var msg vulnMessage
		err := dec.Decode(&msg)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, incomplete("reading the scanner's output: %w\n%.500s", err, out.stdout)
		}
		if c := msg.Config; c != nil {
			if c.ScanMode != "source" || c.ScanLevel != "symbol" {
				return nil, incomplete("the scan was in %q mode at %q level, which doesn't tell what the code calls", c.ScanMode, c.ScanLevel)
			}
			if !releasedGo.MatchString(c.GoVersion) {
				return nil, incomplete("the standard library wasn't checked, because %q isn't a released Go version", c.GoVersion)
			}
			result = &vulnScan{scanner: c.ScannerVersion, goVersion: c.GoVersion}
		}
		if msg.Progress != nil && msg.Progress.Message == govulncheckScanning {
			scanning = true
		}
		if msg.OSV != nil {
			entries = true
		}
		if f := msg.Finding; f != nil {
			if f.OSV == "" || len(f.Trace) == 0 || f.Trace[0].Module == "" {
				return nil, incomplete("the output has a finding without a vulnerability or a module")
			}
			findings = append(findings, *f)
		}
	}
	switch {
	case result == nil:
		return nil, incomplete("the output doesn't say how the scan was configured")
	case !scanning:
		return nil, incomplete("no %q message, so the scan ended before it checked the code, or this scanner version words it differently", govulncheckScanning)
	case !entries:
		return nil, incomplete("the vulnerability data was empty")
	}
	result.findings = findings
	return result, nil
}

// shorten cuts the middle out of long command output. A package that doesn't
// load can bring an error for each package that imports it.
func shorten(output []byte) []byte {
	const end = 2000
	output = bytes.TrimSpace(output)
	if len(output) <= 2*end {
		return output
	}
	cut := fmt.Sprintf("\n[... %d bytes left out ...]\n", len(output)-2*end)
	return slices.Concat(output[:end], []byte(cut), output[len(output)-end:])
}

// judgeFindings sorts the vulnerabilities the code calls into those that have to
// be fixed and those in the standard library that wait for a newer Go minor
// version. Moving to one is a decision of its own, while a patch release of the
// Go version in go.mod is a small step, so a fix in one isn't waited for. Each
// vulnerability gets one line for a module, however many symbols are called: the
// scanner sends a finding for every one, which can be hundreds.
func judgeFindings(findings []vulnFinding, goMod []byte) (toFix, waiting []string, err error) {
	match := regexp.MustCompile(`(?m)^go (\S+)`).FindSubmatch(goMod)
	if match == nil {
		return nil, nil, errors.New("go.mod has no go line")
	}
	ours, err := semver.NewVersion(string(match[1]))
	if err != nil {
		return nil, nil, fmt.Errorf("the go line in go.mod: %w", err)
	}

	fixCalls, waitCalls := map[string][]string{}, map[string][]string{}
	for _, f := range findings {
		// The scanner also reports vulnerable modules and packages whose affected
		// code isn't called. Those findings have no function.
		called := f.Trace[0]
		if called.Function == "" {
			continue
		}
		fix := "no fixed version known"
		if f.FixedVersion != "" {
			fix = "fixed in " + f.FixedVersion
		}
		symbol := called.Function
		if called.Receiver != "" {
			symbol = "(" + called.Receiver + ")." + symbol
		}
		vuln := fmt.Sprintf("%s in %s %s, %s, see https://pkg.go.dev/vuln/%s",
			f.OSV, called.Module, called.Version, fix, f.OSV)

		calls := fixCalls
		if called.Module == "stdlib" && f.FixedVersion != "" {
			fixed, err := semver.NewVersion(f.FixedVersion)
			if err != nil {
				return nil, nil, fmt.Errorf("the fixed version of %s: %w", f.OSV, err)
			}
			if fixed.Minor() > ours.Minor() {
				calls = waitCalls
			}
		}
		calls[vuln] = append(calls[vuln], called.Package+"."+symbol)
	}
	return vulnLines(fixCalls), vulnLines(waitCalls), nil
}

// vulnLines returns a line for each vulnerability, with one of the symbols that
// are called. All of it is sorted, because the scanner's order varies.
func vulnLines(calls map[string][]string) []string {
	var lines []string
	for vuln, symbols := range calls {
		line := vuln + ": calls " + slices.Min(symbols)
		if more := len(symbols) - 1; more > 0 {
			line += fmt.Sprintf(" and %d more", more)
		}
		lines = append(lines, line)
	}
	slices.Sort(lines)
	return lines
}

// Made-up scanner output, with the fields of v1.11.0's that are read here. Modules
// and vulnerabilities are invented: a recorded scan is large and names real ones.
const (
	vulnConfig   = `{"config":{"scanner_name":"govulncheck","scanner_version":"v1.11.0","go_version":"go1.26.12","scan_level":"symbol","scan_mode":"source"}}` + "\n"
	vulnFetching = `{"progress":{"message":"Fetching vulnerabilities from the database..."}}` + "\n"
	vulnEntry    = `{"osv":{"id":"GO-0000-0001"}}` + "\n"
	vulnChecking = `{"progress":{"message":"Checking the code against the vulnerabilities..."}}` + "\n"
	vulnClean    = vulnConfig + vulnFetching + vulnEntry + vulnChecking

	vulnUncalled = `{"finding":{"osv":"GO-0000-0001","fixed_version":"v1.2.1","trace":[{"module":"example.test/parser","version":"v1.2.0","package":"example.test/parser"}]}}` + "\n"
	vulnCalled   = `{"finding":{"osv":"GO-0000-0001","fixed_version":"v1.2.1","trace":[{"module":"example.test/parser","version":"v1.2.0","package":"example.test/parser","function":"Parse"},{"module":"example.test/app","package":"example.test/app","function":"main"}]}}` + "\n"
)

// stdlibFinding is a called finding in the standard library.
func stdlibFinding(id, fixed string) string {
	return fmt.Sprintf(`{"finding":{"osv":%q,"fixed_version":%q,"trace":[{"module":"stdlib","version":"v1.26.12","package":"net/example","function":"Dial"}]}}`+"\n", id, fixed)
}

const vulnGoMod = "module example.test/app\n\ngo 1.26.12\n"

// noPause lets three attempts through without waiting.
var noPause = scanLimits{attempts: 3, each: time.Minute, total: time.Minute}

func TestVulnScanDecision(t *testing.T) {
	const passed = "scan complete, nothing that has to be fixed"
	noFix := strings.Replace(vulnCalled, `"fixed_version":"v1.2.1",`, "", 1)

	tests := []struct {
		name    string
		stdout  string
		stderr  string
		err     error
		pass    bool
		want    []string // in the log or the error
		wantNot []string
	}{
		// Complete scans.
		{name: "nothing found", stdout: vulnClean, pass: true,
			want: []string{passed, "govulncheck v1.11.0", "go1.26.12"}, wantNot: []string{"standard library"}},
		{name: "messages on stderr", stdout: vulnClean, stderr: "go: downloading example.test/parser v1.2.0\n", pass: true,
			want: []string{passed}},
		{name: "uncalled code isn't mentioned", stdout: vulnClean + vulnUncalled, pass: true,
			want: []string{passed}, wantNot: []string{"example.test", "GO-0000"}},
		{name: "third-party code that is called", stdout: vulnClean + vulnUncalled + vulnCalled,
			want: []string{"example.test/parser v1.2.0", "GO-0000-0001", "fixed in v1.2.1", "upgrade each named module"}},
		{name: "third-party code, fix with a minor version above Go's", stdout: vulnClean + strings.Replace(vulnCalled, "v1.2.1", "v1.30.0", 1),
			want: []string{"example.test/parser", "fixed in v1.30.0"}},
		{name: "third-party method", stdout: vulnClean + strings.Replace(vulnCalled, `"function":"Parse"`, `"function":"Parse","receiver":"*Reader"`, 1),
			want: []string{"calls example.test/parser.(*Reader).Parse"}},
		{name: "several symbols of one vulnerability", stdout: vulnClean + strings.Replace(vulnCalled, "Parse", "Scan", 1) + vulnCalled + strings.Replace(vulnCalled, "Parse", "Read", 1),
			want: []string{"calls example.test/parser.Parse and 2 more"}, wantNot: []string{"parser.Scan", "parser.Read"}},
		{name: "one vulnerability in two modules", stdout: vulnClean + vulnCalled + strings.ReplaceAll(vulnCalled, "example.test/parser", "example.test/fork"),
			want: []string{"in example.test/parser v1.2.0", "in example.test/fork v1.2.0"}, wantNot: []string{"more"}},
		{name: "third-party code without a fix", stdout: vulnClean + noFix,
			want: []string{"example.test/parser v1.2.0", "GO-0000-0001", "no fixed version known"}},
		{name: "standard library, newer minor version", stdout: vulnClean + stdlibFinding("GO-0000-0002", "v1.27.3"), pass: true,
			want: []string{passed, "first fix after go1.26.12 needs a newer Go minor version", "GO-0000-0002", "v1.27.3"}},
		{name: "standard library, release candidate of a newer minor version", stdout: vulnClean + stdlibFinding("GO-0000-0002", "v1.27.0-rc.2"), pass: true,
			want: []string{passed, "GO-0000-0002"}},
		{name: "standard library, patch release", stdout: vulnClean + stdlibFinding("GO-0000-0003", "v1.26.13"),
			want: []string{"stdlib", "GO-0000-0003", "raise the go line"}},
		{name: "standard library without a fix", stdout: vulnClean + stdlibFinding("GO-0000-0004", ""),
			want: []string{"GO-0000-0004", "no fixed version known"}},
		{name: "allowed finding beside one that isn't", stdout: vulnClean + stdlibFinding("GO-0000-0002", "v1.27.3") + vulnCalled,
			want: []string{"GO-0000-0001"}, wantNot: []string{"GO-0000-0002"}},

		// Broken ones.
		{name: "command failed", stderr: "go: example.test/scanner requires go >= 1.99.0\n", err: errors.New("exit status 1"),
			want: []string{"didn't complete a scan", "exit status 1", "requires go >= 1.99.0"}},
		{name: "crash after output that looks complete", stdout: vulnClean, stderr: "panic: made up\n", err: errors.New("exit status 2"),
			want: []string{"didn't complete a scan", "panic: made up"}},
		{name: "long error output", stderr: "first line\n" + strings.Repeat("in between\n", 10000) + "last line\n", err: errors.New("exit status 1"),
			want: []string{"first line", "bytes left out", "last line"}, wantNot: []string{strings.Repeat("in between\n", 400)}},
		{name: "no output", want: []string{"didn't complete a scan"}},
		{name: "output that isn't JSON", stdout: "proxy says no\n",
			want: []string{"didn't complete a scan", "proxy says no"}},
		{name: "output cut off inside a message", stdout: vulnClean + vulnCalled[:60],
			want: []string{"didn't complete a scan", "unexpected EOF"}},
		{name: "output without a config", stdout: vulnFetching + vulnEntry + vulnChecking,
			want: []string{"didn't complete a scan", "configured"}},
		{name: "scan that doesn't look at calls", stdout: strings.Replace(vulnClean, `"symbol"`, `"module"`, 1),
			want: []string{"didn't complete a scan", `"module" level`}},
		{name: "scan of a binary", stdout: strings.Replace(vulnClean, `"source"`, `"binary"`, 1),
			want: []string{"didn't complete a scan", `"binary" mode`}},
		{name: "end while fetching", stdout: vulnConfig + vulnFetching, stderr: "fetching vulnerabilities: made up\n",
			want: []string{"didn't complete a scan", "fetching vulnerabilities: made up"}},
		{name: "end after the entries, before the check", stdout: vulnConfig + vulnFetching + vulnEntry,
			want: []string{"didn't complete a scan", "ended before it checked the code"}},
		{name: "custom Go build", stdout: strings.Replace(vulnClean, "go1.26.12", "go1.26.12-custom", 1),
			want: []string{"didn't complete a scan", "standard library wasn't checked", "go1.26.12-custom"}},
		{name: "Go built with an experiment", stdout: strings.Replace(vulnClean, "go1.26.12", "go1.26.12-X:made-up", 1),
			want: []string{"didn't complete a scan", "go1.26.12-X:made-up"}},
		{name: "release candidate of Go", stdout: strings.Replace(vulnClean, "go1.26.12", "go1.27rc1", 1), pass: true,
			want: []string{passed}},
		{name: "empty vulnerability data", stdout: vulnConfig + vulnFetching + vulnChecking,
			want: []string{"didn't complete a scan", "data was empty"}},
		{name: "finding without a trace", stdout: vulnClean + `{"finding":{"osv":"GO-0000-0001"}}`,
			want: []string{"didn't complete a scan"}},
		{name: "finding without a vulnerability", stdout: vulnClean + `{"finding":{"trace":[{"module":"example.test/parser"}]}}`,
			want: []string{"didn't complete a scan"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := checkVulns(func(context.Context) scanOutput {
				return scanOutput{[]byte(tt.stdout), []byte(tt.stderr), tt.err}
			}, noPause, []byte(vulnGoMod))
			if (err == nil) != tt.pass {
				t.Fatalf("passed = %t, want %t\nlog: %s\nerror: %v", err == nil, tt.pass, got, err)
			}
			if err != nil {
				got = err.Error()
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Errorf("message lacks %q:\n%s", want, got)
				}
			}
			for _, not := range tt.wantNot {
				if strings.Contains(got, not) {
					t.Errorf("message has %q:\n%s", not, got)
				}
			}
		})
	}
}

func TestVulnScanAttempts(t *testing.T) {
	broken := func(why string) scanOutput {
		return scanOutput{stderr: []byte(why), err: errors.New("exit status 1")}
	}
	good := scanOutput{stdout: []byte(vulnClean)}

	// check hands out the outputs in order and returns the number of attempts.
	check := func(limits scanLimits, outputs ...scanOutput) (int, error) {
		n := 0
		_, err := checkVulns(func(context.Context) scanOutput {
			n++
			return outputs[n-1]
		}, limits, []byte(vulnGoMod))
		return n, err
	}

	t.Run("a good scan after a failed one passes", func(t *testing.T) {
		if n, err := check(noPause, broken("no route"), good); err != nil || n != 2 {
			t.Errorf("attempts = %d, error = %v; want 2 and none", n, err)
		}
	})

	t.Run("three failed ones fail and show each error", func(t *testing.T) {
		n, err := check(noPause, broken("first cause"), broken("second cause"), broken("third cause"), good)
		if err == nil || n != 3 {
			t.Fatalf("attempts = %d, error = %v; want 3 and an error", n, err)
		}
		for _, want := range []string{"first cause", "second cause", "third cause"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error lacks %q:\n%v", want, err)
			}
		}
	})

	t.Run("a complete scan with a finding isn't repeated", func(t *testing.T) {
		n, err := check(noPause, scanOutput{stdout: []byte(vulnClean + vulnCalled)}, good)
		if err == nil || n != 1 {
			t.Errorf("attempts = %d, error = %v; want 1 and an error", n, err)
		}
	})

	t.Run("no attempt starts once the time for all is up", func(t *testing.T) {
		limits := scanLimits{attempts: 3, each: time.Minute, total: 10 * time.Millisecond, pause: time.Hour}
		if n, err := check(limits, broken("no route"), good); err == nil || n != 1 {
			t.Errorf("attempts = %d, error = %v; want 1 and an error", n, err)
		}
	})

	t.Run("a stopped attempt says so", func(t *testing.T) {
		_, err := checkVulns(func(ctx context.Context) scanOutput {
			<-ctx.Done()
			return scanOutput{err: ctx.Err()}
		}, scanLimits{attempts: 1, each: 10 * time.Millisecond, total: time.Minute}, []byte(vulnGoMod))
		if err == nil || !strings.Contains(err.Error(), "stopped at the time limit") {
			t.Errorf("error = %v; want one that names the time limit", err)
		}
	})

	t.Run("a hung attempt is stopped and leaves time for another", func(t *testing.T) {
		n := 0
		limits := scanLimits{attempts: 3, each: 10 * time.Millisecond, total: time.Minute}
		_, err := checkVulns(func(ctx context.Context) scanOutput {
			if n++; n > 1 {
				return good
			}
			<-ctx.Done()
			return scanOutput{err: ctx.Err()}
		}, limits, []byte(vulnGoMod))
		if err != nil || n != 2 {
			t.Errorf("attempts = %d, error = %v; want 2 and none", n, err)
		}
	})
}
