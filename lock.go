package branchgavel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
)

// Lock records a verified, exact package and feature closure.
type Lock struct {
	Schema  int     `json:"schema"`
	Catalog string  `json:"catalog_sha256"`
	Request string  `json:"request_sha256"`
	Entries []Entry `json:"entries"`
}

// Entry identifies a selected release and all activated features.
type Entry struct {
	Package  string   `json:"package"`
	Version  string   `json:"version"`
	Features []string `json:"features,omitempty"`
}

func DecodeLock(reader io.Reader) (Lock, error) {
	var lock Lock
	err := decode(reader, &lock)
	return lock, err
}

func buildLock(input *indexed, s *solver) (*Lock, error) {
	chosen := make(map[string]string)
	allFeatures := make(map[string]map[string]bool)
	for v, release := range s.form.releases {
		if s.eval(v) != 1 {
			continue
		}
		if _, exists := chosen[release.name]; exists {
			return nil, fmt.Errorf("solver chose multiple versions of %s", release.name)
		}
		chosen[release.name] = release.release.Version
	}
	for feature, v := range s.form.features {
		if s.eval(v) != 1 {
			continue
		}
		if allFeatures[feature.name] == nil {
			allFeatures[feature.name] = make(map[string]bool)
		}
		allFeatures[feature.name][feature.feature] = true
	}
	lock := &Lock{Schema: 1, Catalog: input.catHash, Request: input.reqHash, Entries: make([]Entry, 0, len(chosen))}
	for _, name := range sortedKeys(chosen) {
		entry := Entry{Package: name, Version: chosen[name]}
		if len(allFeatures[name]) != 0 {
			entry.Features = sortedKeys(allFeatures[name])
		}
		lock.Entries = append(lock.Entries, entry)
	}
	return lock, nil
}

// ValidateLock checks a concrete assignment via a graph walk independent of
// the formula compiler and search engine.
func ValidateLock(catalog Catalog, request Request, lock Lock) error {
	input, err := prepare(catalog, request)
	if err != nil {
		return err
	}
	return validate(input, lock)
}

type activation struct{ pkg, feature string }

func validate(input *indexed, lock Lock) error {
	if lock.Schema != 1 || lock.Catalog != input.catHash || lock.Request != input.reqHash {
		return errors.New("lock schema, catalog fingerprint or request fingerprint differs")
	}
	if len(lock.Entries) > maxPackages {
		return errors.New("too many locked packages")
	}
	selected := make(map[string]candidate)
	specified := make(map[string][]string)
	for _, e := range lock.Entries {
		if _, exists := selected[e.Package]; exists {
			return fmt.Errorf("duplicate locked package %s", e.Package)
		}
		var found bool
		for _, row := range input.byName[e.Package] {
			if e.Version == row.release.Version {
				selected[e.Package] = row
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("lock references unavailable release %s@%s", e.Package, e.Version)
		}
		checked, err := features(e.Features)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Package, err)
		}
		specified[e.Package] = checked
	}
	used := make(map[activation]bool)
	var queue []activation
	add := func(item activation) {
		if !used[item] {
			used[item] = true
			queue = append(queue, item)
		}
	}
	require := func(edge Dependency, source string) error {
		row, ok := selected[edge.Package]
		if !ok {
			return fmt.Errorf("%s requires missing locked package %s", source, edge.Package)
		}
		if !input.ranges[edge.Range].Matches(row.version) {
			return fmt.Errorf("%s requires %s %s, lock selects %s", source, edge.Package, edge.Range, row.version)
		}
		add(activation{pkg: edge.Package})
		for _, f := range edge.Features {
			if _, ok := row.release.Features[f]; !ok {
				return fmt.Errorf("%s requests undeclared feature %s/%s", source, edge.Package, f)
			}
			add(activation{edge.Package, f})
		}
		return nil
	}
	for _, root := range input.request.Roots {
		if err := require(root, "root request"); err != nil {
			return err
		}
	}
	for head := 0; head < len(queue); head++ {
		item := queue[head]
		r := selected[item.pkg]
		source := item.pkg + "@" + r.release.Version
		if item.feature != "" {
			for _, feature := range r.release.Features[item.feature] {
				add(activation{item.pkg, feature})
			}
		}
		for _, dep := range r.release.Dependencies {
			if dep.When == item.feature {
				if err := require(dep, source); err != nil {
					return err
				}
			}
		}
	}
	active := make(map[string][]string)
	for item := range used {
		if item.feature != "" {
			active[item.pkg] = append(active[item.pkg], item.feature)
		}
	}
	for _, name := range sortedKeys(selected) {
		if !used[activation{pkg: name}] {
			return fmt.Errorf("lock includes unreachable package %s", name)
		}
		slices.Sort(active[name])
		if !slices.Equal(active[name], specified[name]) {
			return fmt.Errorf("locked features for %s differ from its reachable feature closure", name)
		}
	}
	return nil
}

// UpgradeRequest names one direct root and selects whether other versions are
// allowed to move when the required closure changes.
type UpgradeRequest struct {
	Target       string `json:"target"`
	AllowChanges bool   `json:"allow_changes"`
}

// Change shows the package identity and feature set before and after a plan.
type Change struct {
	Package string `json:"package"`
	Before  *Entry `json:"before,omitempty"`
	After   *Entry `json:"after,omitempty"`
}

// Plan holds a candidate lock and the resulting package changes.
type Plan struct {
	Upgrade UpgradeRequest `json:"upgrade"`
	Result  Result         `json:"result"`
	Changes []Change       `json:"changes,omitempty"`
}

func DecodePlan(reader io.Reader) (Plan, error) {
	var plan Plan
	err := decodeSized(reader, &plan, 16<<20)
	return plan, err
}

// Upgrade verifies the baseline against its own snapshot, then chooses a newer
// release of one root under the current offline catalog.
func Upgrade(ctx context.Context, baseline Catalog, current Catalog, request Request, lock Lock, options UpgradeRequest, limits Limits) (Plan, error) {
	input, policy, err := prepareUpgrade(baseline, current, request, lock, options)
	if err != nil {
		return Plan{}, err
	}
	result, err := resolve(ctx, input, policy, limits)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{Upgrade: options, Result: result}
	if result.Lock != nil {
		plan.Changes = changes(lock.Entries, result.Lock.Entries)
	}
	return plan, nil
}

func prepareUpgrade(baseline Catalog, current Catalog, request Request, lock Lock, options UpgradeRequest) (*indexed, restrictions, error) {
	if err := ValidateLock(baseline, request, lock); err != nil {
		return nil, restrictions{}, fmt.Errorf("invalid baseline lock: %w", err)
	}
	input, err := prepare(current, request)
	if err != nil {
		return nil, restrictions{}, err
	}
	var root bool
	for _, edge := range input.request.Roots {
		root = root || edge.Package == options.Target
	}
	if !root {
		return nil, restrictions{}, errors.New("upgrade target must be a direct root")
	}
	policy := restrictions{upgrade: options.Target, pinned: make(map[string]string)}
	for _, e := range lock.Entries {
		if e.Package == options.Target {
			policy.minimum, err = ParseVersion(e.Version)
			if err != nil {
				return nil, restrictions{}, err
			}
		} else if !options.AllowChanges {
			policy.pinned[e.Package] = e.Version
		}
	}
	return input, policy, nil
}

func changes(old, new []Entry) []Change {
	byName := make(map[string]Change)
	for _, entry := range old {
		byName[entry.Package] = Change{Package: entry.Package, Before: &entry}
	}
	for _, entry := range new {
		change := byName[entry.Package]
		change.Package, change.After = entry.Package, &entry
		byName[entry.Package] = change
	}
	var result []Change
	for _, name := range sortedKeys(byName) {
		c := byName[name]
		if c.Before == nil || c.After == nil || c.Before.Version != c.After.Version ||
			!slices.Equal(c.Before.Features, c.After.Features) {
			result = append(result, c)
		}
	}
	return result
}

// Snapshot binds a lock to the inputs used to generate it.
type Snapshot struct {
	Catalog Catalog
	Request Request
	Lock    Lock
}

// DiffLocks validates both closures independently before comparing selections.
// Input order does not change the result, and caller-owned slices are untouched.
func DiffLocks(before, after Snapshot) ([]Change, error) {
	for i, s := range []Snapshot{before, after} {
		if err := ValidateLock(s.Catalog, s.Request, s.Lock); err != nil {
			return nil, fmt.Errorf("invalid %s lock: %w", []string{"before", "after"}[i], err)
		}
	}
	canonical := func(l Lock) []Entry {
		entries := slices.Clone(l.Entries)
		for i, e := range entries {
			entries[i].Features = slices.Sorted(slices.Values(e.Features))
		}
		return entries
	}
	return changes(canonical(before.Lock), canonical(after.Lock)), nil
}
