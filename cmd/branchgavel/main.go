package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/orivstelq/branchgavel"
)

func main() {
	status, err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "branchgavel:", err)
	}
	os.Exit(status)
}

func help(output io.Writer) {
	fmt.Fprintln(output, `Usage:
  branchgavel resolve [flags] CATALOG REQUEST
  branchgavel verify-lock CATALOG REQUEST LOCK
  branchgavel diff-lock OLD_CATALOG OLD_REQUEST OLD_LOCK NEW_CATALOG NEW_REQUEST NEW_LOCK
  branchgavel explain CATALOG REQUEST RESULT
  branchgavel upgrade [flags] BASELINE CATALOG REQUEST LOCK TARGET
  branchgavel explain-upgrade BASELINE CATALOG REQUEST LOCK PLAN
  branchgavel import-npm [-version RELEASE] PACKUMENT
  branchgavel merge CATALOG [CATALOG ...]
  branchgavel version`)
}

func run(ctx context.Context, args []string, stdin io.Reader, output, diagnostics io.Writer) (int, error) {
	if len(args) == 0 {
		help(diagnostics)
		return 64, errors.New("choose a subcommand")
	}
	command, paths := args[0], args[1:]
	switch command {
	case "help", "-h", "--help":
		help(output)
		return 0, nil
	case "version", "--version":
		return writeText(output, "branchgavel 0.1.0")
	case "import-npm":
		return importNPM(paths, stdin, output, diagnostics)
	case "merge":
		if len(paths) < 1 || len(paths) > 16 {
			return 64, errors.New("merge accepts 1 to 16 catalog paths")
		}
		var catalogs []branchgavel.Catalog
		for _, name := range paths {
			catalog, err := load(name, stdin, branchgavel.DecodeCatalog)
			if err != nil {
				return 64, err
			}
			catalogs = append(catalogs, catalog)
		}
		catalog, err := branchgavel.Merge(catalogs...)
		if err != nil {
			return 64, err
		}
		return writeJSON(output, 0, catalog)
	case "resolve", "upgrade":
		return solve(ctx, command, paths, stdin, output, diagnostics)
	case "diff-lock":
		if len(paths) != 6 {
			return 64, errors.New("diff-lock requires two catalog, request and lock triples")
		}
		var pair [2]branchgavel.Snapshot
		for i := range pair {
			files := paths[i*3:]
			catalog, request, err := inputs(files, stdin)
			if err != nil {
				return 64, err
			}
			lock, err := load(files[2], stdin, branchgavel.DecodeLock)
			if err != nil {
				return 64, err
			}
			pair[i] = branchgavel.Snapshot{Catalog: catalog, Request: request, Lock: lock}
		}
		delta, err := branchgavel.DiffLocks(pair[0], pair[1])
		if err != nil {
			return 1, err
		}
		if delta == nil {
			delta = []branchgavel.Change{}
		}
		return writeJSON(output, 0, struct {
			Schema  int                  `json:"schema"`
			Changes []branchgavel.Change `json:"changes"`
		}{1, delta})
	case "verify-lock", "explain":
		if len(paths) != 3 {
			return 64, fmt.Errorf("%s requires three paths", command)
		}
		catalog, request, err := inputs(paths, stdin)
		if err != nil {
			return 64, err
		}
		if command == "verify-lock" {
			lock, err := load(paths[2], stdin, branchgavel.DecodeLock)
			if err != nil {
				return 64, err
			}
			if err := branchgavel.ValidateLock(catalog, request, lock); err != nil {
				return 1, err
			}
			return writeText(output, "Lock verified.")
		}
		result, err := load(paths[2], stdin, branchgavel.DecodeResult)
		if err != nil {
			return 64, err
		}
		if result.Schema != 1 || result.Status != branchgavel.Unsatisfiable || result.Proof == nil {
			return 64, errors.New("explain requires a schema-one unsatisfiable result")
		}
		if err := branchgavel.VerifyProof(ctx, catalog, request, *result.Proof); err != nil {
			return 1, err
		}
		return explain(output, *result.Proof)
	case "explain-upgrade":
		if len(paths) != 5 {
			return 64, errors.New("explain-upgrade requires BASELINE CATALOG REQUEST LOCK PLAN")
		}
		old, catalog, request, lock, err := upgradeInputs(paths, stdin)
		if err != nil {
			return 64, err
		}
		plan, err := load(paths[4], stdin, branchgavel.DecodePlan)
		if err != nil {
			return 64, err
		}
		result := plan.Result
		if result.Schema != 1 || result.Status != branchgavel.Unsatisfiable || result.Proof == nil {
			return 64, errors.New("explain-upgrade requires an unsatisfiable plan")
		}
		if err := branchgavel.VerifyUpgradeProof(ctx, old, catalog, request, lock, plan.Upgrade, *result.Proof); err != nil {
			return 1, err
		}
		return explain(output, *result.Proof)
	default:
		return 64, fmt.Errorf("unknown command %q", command)
	}
}

func solve(ctx context.Context, command string, paths []string, stdin io.Reader, output, diagnostics io.Writer) (int, error) {
	limits := branchgavel.DefaultLimits()
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	flags.IntVar(&limits.Work, "work", limits.Work, "maximum solver work units")
	flags.IntVar(&limits.ProofSteps, "proof-steps", limits.ProofSteps, "maximum retained resolution steps")
	flags.DurationVar(&limits.Timeout, "timeout", limits.Timeout, "deadline for search")
	onlyLock := flags.Bool("lock-only", false, "emit a lock on success")
	options := branchgavel.UpgradeRequest{}
	if command == "upgrade" {
		flags.BoolVar(&options.AllowChanges, "allow-changes", false, "allow other locked versions to change")
	}
	if err := flags.Parse(paths); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 64, err
	}
	var result branchgavel.Result
	var body any
	if command == "resolve" {
		if flags.NArg() != 2 {
			return 64, errors.New("resolve requires CATALOG REQUEST")
		}
		catalog, request, err := inputs(flags.Args(), stdin)
		if err != nil {
			return 64, err
		}
		result, err = branchgavel.Resolve(ctx, catalog, request, limits)
		if err != nil {
			return 64, err
		}
		body = result
	} else {
		if flags.NArg() != 5 {
			return 64, errors.New("upgrade requires BASELINE CATALOG REQUEST LOCK TARGET")
		}
		old, catalog, request, lock, err := upgradeInputs(flags.Args(), stdin)
		if err != nil {
			return 64, err
		}
		options.Target = flags.Arg(4)
		plan, err := branchgavel.Upgrade(ctx, old, catalog, request, lock, options, limits)
		if err != nil {
			return 64, err
		}
		result, body = plan.Result, plan
	}
	code := 0
	switch result.Status {
	case branchgavel.Unsatisfiable:
		code = 1
	case branchgavel.Indeterminate:
		code = 2
	}
	if *onlyLock {
		if result.Lock == nil {
			return code, fmt.Errorf("%s (rerun without -lock-only for diagnostics)", result.Status)
		}
		body = result.Lock
	}
	return writeJSON(output, code, body)
}

func importNPM(args []string, stdin io.Reader, output, diagnostics io.Writer) (int, error) {
	flags := flag.NewFlagSet("import-npm", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	version := flags.String("version", "", "project one exact release from the saved metadata")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, nil
		}
		return 64, err
	}
	if flags.NArg() != 1 {
		return 64, errors.New("import-npm requires one saved packument")
	}
	catalog, err := load(flags.Arg(0), stdin, func(r io.Reader) (branchgavel.Catalog, error) { return branchgavel.ImportNPM(r, *version) })
	if err != nil {
		return 64, err
	}
	return writeJSON(output, 0, catalog)
}

func load[T any](path string, stdin io.Reader, decode func(io.Reader) (T, error)) (T, error) {
	if path == "-" {
		return decode(stdin)
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		var zero T
		return zero, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		var zero T
		return zero, errors.Join(fmt.Errorf("%q must be a regular file", path), err)
	}
	return decode(file)
}

func inputs(paths []string, stdin io.Reader) (branchgavel.Catalog, branchgavel.Request, error) {
	catalog, err := load(paths[0], stdin, branchgavel.DecodeCatalog)
	if err != nil {
		return catalog, branchgavel.Request{}, err
	}
	request, err := load(paths[1], stdin, branchgavel.DecodeRequest)
	return catalog, request, err
}

func upgradeInputs(paths []string, stdin io.Reader) (branchgavel.Catalog, branchgavel.Catalog, branchgavel.Request, branchgavel.Lock, error) {
	base, err := load(paths[0], stdin, branchgavel.DecodeCatalog)
	if err != nil {
		return base, branchgavel.Catalog{}, branchgavel.Request{}, branchgavel.Lock{}, err
	}
	catalog, request, err := inputs(paths[1:], stdin)
	if err != nil {
		return base, catalog, request, branchgavel.Lock{}, err
	}
	lock, err := load(paths[3], stdin, branchgavel.DecodeLock)
	return base, catalog, request, lock, err
}

func writeJSON(writer io.Writer, status int, data any) (int, error) {
	encoder := json.NewEncoder(writer)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(data); err != nil {
		return 74, err
	}
	return status, nil
}

func writeText(writer io.Writer, data string) (int, error) {
	if _, err := fmt.Fprintln(writer, data); err != nil {
		return 74, err
	}
	return 0, nil
}

func explain(output io.Writer, proof branchgavel.Proof) (int, error) {
	var content strings.Builder
	fmt.Fprintln(&content, "Verified contradiction. These rules participate in the proof:")
	seen := make(map[string]bool)
	for _, source := range proof.Sources {
		rule := source.Origin
		var line string
		owner := rule.Owner
		if rule.Release != "" {
			owner += "@" + rule.Release
		}
		switch rule.Kind {
		case "one_version":
			line = fmt.Sprintf("At most one release of %s may be selected.", owner)
		case "root", "dependency":
			if rule.Kind == "root" {
				owner = "The root request"
			}
			if rule.Feature != "" {
				owner += " with feature " + rule.Feature
			}
			line = fmt.Sprintf("%s requires %s %s.", owner, rule.Target, rule.Range)
			if len(rule.Needs) != 0 {
				line += " Requested features: " + strings.Join(rule.Needs, ", ") + "."
			}
			if rule.Matching == 0 {
				line += " No catalog release matches."
			}
		case "feature_support":
			line = fmt.Sprintf("Feature %s/%s requires a release that declares it.", owner, rule.Feature)
		case "feature_implies":
			line = fmt.Sprintf("Feature %s of %s activates %s.", rule.Feature, owner, strings.Join(rule.Needs, ", "))
		case "feature_request":
			if owner == "" {
				owner = "The root request"
			} else if rule.Feature != "" {
				owner += " with feature " + rule.Feature
			}
			line = fmt.Sprintf("%s activates %s on %s.", owner, strings.Join(rule.Needs, ", "), rule.Target)
		case "keep_locked":
			line = fmt.Sprintf("The plan excludes %s because the baseline pins %s.", owner, rule.Range)
		case "upgrade_minimum":
			line = fmt.Sprintf("The plan excludes %s because it requires %s.", owner, rule.Range)
		}
		if line != "" && !seen[line] {
			seen[line] = true
			fmt.Fprintf(&content, "  - %s\n", line)
		}
	}
	return writeText(output, strings.TrimSuffix(content.String(), "\n"))
}
