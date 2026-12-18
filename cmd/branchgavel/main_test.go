package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/orivstelq/branchgavel"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIWorkflows(t *testing.T) {
	dir := filepath.Join("..", "..", "examples")
	catalog := filepath.Join(dir, "catalog.json")
	baseline := filepath.Join(dir, "baseline.json")
	request := filepath.Join(dir, "request.json")
	conflict := filepath.Join(dir, "conflict.json")
	ctx := context.Background()
	var output, diagnostic bytes.Buffer
	invoke := func(args ...string) int {
		t.Helper()
		output.Reset()
		diagnostic.Reset()
		status, err := run(ctx, args, strings.NewReader(""), &output, &diagnostic)
		if err != nil {
			t.Fatalf("%v: %v (%s)", args, err, diagnostic.String())
		}
		return status
	}
	if invoke("resolve", "-work", "1", catalog, request) != 2 || !strings.Contains(output.String(), "work_budget") {
		t.Fatal("expected an indeterminate result")
	}
	if invoke("resolve", catalog, conflict) != 1 || !strings.Contains(output.String(), "unsatisfiable") {
		t.Fatal("expected a checked conflict")
	}
	result := output.String()
	output.Reset()
	status, err := run(ctx, []string{"explain", catalog, conflict, "-"}, strings.NewReader(result), &output, &diagnostic)
	if err != nil || status != 0 || !strings.Contains(output.String(), "requires codec ^3.0.0") {
		t.Fatalf("conflict explanation %d %v %s", status, err, output.String())
	}
	if invoke("resolve", "-lock-only", baseline, request) != 0 {
		t.Fatal("expected baseline lock")
	}
	lock := output.String()
	output.Reset()
	status, err = run(ctx, []string{"upgrade", "-allow-changes", baseline, catalog, request, "-", "studio"},
		strings.NewReader(lock), &output, &diagnostic)
	if err != nil || status != 0 || !strings.Contains(output.String(), "2.1.0") {
		t.Fatalf("upgrade plan %d %v %s", status, err, output.String())
	}
}

func TestNamedInputMustBeARegularFile(t *testing.T) {
	_, err := load(t.TempDir(), strings.NewReader(""), func(r io.Reader) (string, error) {
		t.Error("attempted to decode nonregular file")
		return "", nil
	})
	if err == nil {
		t.Fatal("accepted directory as input")
	}
}

func TestDiffLock(t *testing.T) {
	dir := t.TempDir()
	catalog := "../../examples/catalog.json"
	request := "../../examples/request.json"
	plain := filepath.Join(dir, "plain.json")
	if err := os.WriteFile(plain, []byte(`{"schema":1,"roots":[{"package":"studio","range":"*"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(want int, args ...string) string {
		t.Helper()
		var out bytes.Buffer
		code, err := run(context.Background(), args, strings.NewReader(""), &out, io.Discard)
		if code != want || (code == 0) != (err == nil) || code != 0 && out.Len() != 0 {
			t.Fatalf("%v: %d %v %s", args, code, err, out.String())
		}
		return out.String()
	}
	resolve := func(req string) string {
		path := filepath.Join(dir, filepath.Base(req)+".lock")
		if err := os.WriteFile(path, []byte(invoke(0, "resolve", "-lock-only", catalog, req)), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a, b := resolve(plain), resolve(request)
	invoke(64, "diff-lock")
	invoke(1, "diff-lock", catalog, request, a, catalog, request, b)
	invoke(1, "diff-lock", catalog, plain, a, catalog, plain, b)
	same := invoke(0, "diff-lock", catalog, plain, a, catalog, plain, a)
	if !strings.Contains(same, `"changes": []`) {
		t.Fatal(same)
	}
	for _, reverse := range []bool{false, true} {
		if reverse {
			plain, request = request, plain
			a, b = b, a
		}
		raw := invoke(0, "diff-lock", catalog, plain, a, catalog, request, b)
		var report struct {
			Schema  int
			Changes []branchgavel.Change
		}
		if err := json.Unmarshal([]byte(raw), &report); err != nil {
			t.Fatal(err)
		}
		c := report.Changes
		if report.Schema != 1 || len(c) != 3 || c[0].Package != "palette" || c[1].Package != "studio" || c[2].Package != "views" ||
			(c[0].After == nil) != reverse || (c[2].Before != nil) != reverse || c[1].Before == nil || c[1].After == nil || c[1].Before.Version != c[1].After.Version {
			t.Fatal(raw)
		}
	}
}
