package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"vantaloom.dev/sdk/go/fsutil"
)

// The switched-off skills of one scope: a JSON list of names next to the scope's skills (disabled.json).

func readDisabled(file string) (map[string]bool, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}
	return out, nil
}

func writeDisabled(file string, set map[string]bool) error {
	names := make([]string, 0, len(set))
	for n, off := range set {
		if off {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	raw, err := json.MarshalIndent(names, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.AtomicWriteFile(file, raw, false)
}
