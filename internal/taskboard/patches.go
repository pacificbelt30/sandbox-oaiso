package taskboard

import (
	"bytes"
	"context"
	"fmt"
	"slices"
)

// Only previously checked, literal paths reach Git. Bound argv independently
// of the 512-file limit; a single path can be up to 4096 bytes.
func reviewPatches(ctx context.Context, r Repository, base string, tracked, untracked []string) (map[string]string, error) {
	patches := make(map[string]string, len(tracked)+len(untracked))
	remaining := MaxPatch
	for group, names := range [][]string{tracked, untracked} {
		if len(names) == 0 {
			continue
		}
		var env []string
		args := []string{"diff", "--raw", "-z", "--patch", "--binary", "--full-index", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color"}
		if group == 1 {
			// One private index for all new files. Never stage in the user's
			// index or include unselected paths from the worktree.
			index, cleanup, err := temporaryIndex()
			if err != nil {
				return nil, err
			}
			defer cleanup()
			env = []string{"GIT_INDEX_FILE=" + index}
			if _, err := r.run(ctx, env, nil, "read-tree", "--empty"); err != nil {
				return nil, err
			}
			args = append(args, "--cached", "--")
		} else {
			args = append(args, base, "--")
		}
		for len(names) > 0 {
			n, size := 0, 0
			for n < len(names) && size+len(names[n])+1 <= 64<<10 {
				size += len(names[n]) + 1
				n++
			}
			if n == 0 {
				return nil, fmt.Errorf("review path is too long")
			}
			batch := names[:n]
			names = names[n:]
			if env != nil {
				if _, err := r.run(ctx, env, nil, append([]string{"add", "--"}, batch...)...); err != nil {
					return nil, err
				}
			}
			// Allow space for the raw name, modes and two full SHA-256 IDs
			// per entry. Only patch bytes count toward the review limit.
			data, err := r.runLimit(ctx, env, nil, remaining+size+n*160+1, append(args, batch...)...)
			if err != nil {
				return nil, err
			}
			used, err := splitPatches(data, batch, patches)
			if err != nil {
				return nil, err
			}
			remaining -= used
			if remaining < 0 {
				return nil, fmt.Errorf("review exceeds 32 MiB")
			}
		}
	}
	return patches, nil
}

// --raw -z --patch gives the exact, unquoted paths in patch order. A patch
// body line always has a diff indicator or binary encoding; only a file
// boundary can start with "diff --git " in column one.
func splitPatches(data []byte, names []string, patches map[string]string) (int, error) {
	raw, body, ok := bytes.Cut(data, []byte{0, 0})
	if !ok {
		return 0, fmt.Errorf("incomplete Git review; refresh workspace")
	}
	size := len(body)
	for range names {
		meta, fields, found := bytes.Cut(raw, []byte{0})
		name, rest, _ := bytes.Cut(fields, []byte{0})
		if !found || !bytes.HasPrefix(meta, []byte(":")) || !bytes.HasPrefix(body, []byte("diff --git ")) {
			return 0, fmt.Errorf("invalid Git patch boundary")
		}
		path := string(name)
		if _, allowed := slices.BinarySearch(names, path); !allowed || patches[path] != "" {
			return 0, fmt.Errorf("unexpected Git review path; refresh workspace")
		}
		end := len(body)
		if next := bytes.Index(body, []byte("\ndiff --git ")); next >= 0 {
			end = next + 1
		}
		patches[path] = string(body[:end])
		raw, body = rest, body[end:]
	}
	if len(raw) != 0 || len(body) != 0 {
		return 0, fmt.Errorf("change list and patches differ; refresh workspace")
	}
	return size, nil
}
