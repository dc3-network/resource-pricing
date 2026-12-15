// resource-pricing: a public dataset of cloud and hardware list prices.
// Copyright (C) 2026 DC3 Network Inc.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package mage

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/magefile/mage/mg"
	"github.com/magefile/mage/sh"
	"github.com/smoxy-io/goSDK/util/errors"
)

type Data mg.Namespace

const (
	botName  = "github-actions[bot]"
	botEmail = "41898282+github-actions[bot]@users.noreply.github.com"
	// compactAfter is the age of data commits that compaction squashes.
	compactAfter = "90 days ago"
)

var ErrCopy = errors.New("copy %s: %s")

// Fetch shallow-fetches the data branch into a worktree at DATA_DIR, or creates an empty DATA_DIR when the branch does not exist yet.
func (Data) Fetch() error {
	dir := dataDir()

	if err := emptyOrMissing(dir); err != nil {
		return err
	}

	if !fetchData() {
		fmt.Println("branch " + dataBranch + " does not exist yet; starting from an empty data tree")

		return os.MkdirAll(dir, 0o755)
	}

	return sh.RunV("git", "worktree", "add", "--detach", dir, "FETCH_HEAD")
}

// Publish commits DATA_DIR to the data branch and pushes, only if a data file changed. The branch is created as an orphan when missing.
func (Data) Publish() error {
	dir := publishDir()

	if err := emptyOrMissing(dir); err != nil {
		return err
	}

	if fetchData() {
		if err := sh.RunV("git", "worktree", "add", "--detach", dir, "FETCH_HEAD"); err != nil {
			return err
		}
	} else if err := sh.RunV("git", "worktree", "add", "--orphan", "-b", dataBranch+"-publish", dir); err != nil {
		return err
	}

	if err := mirror(dataDir(), dir); err != nil {
		return err
	}

	if err := sh.RunV("git", "-C", dir, "add", "--all"); err != nil {
		return err
	}

	// git diff --quiet exits 0 when nothing is staged and 1 when something is.
	dErr := sh.Run("git", "-C", dir, "diff", "--cached", "--quiet")

	if dErr == nil {
		fmt.Println("no data files changed; nothing to commit")

		return nil
	}

	if sh.ExitStatus(dErr) != 1 {
		return dErr
	}

	msg := "data: update " + time.Now().UTC().Format(time.DateOnly)

	if err := sh.RunV("git", "-C", dir, "-c", "user.name="+botName, "-c", "user.email="+botEmail, "commit", "--quiet", "-m", msg); err != nil {
		return err
	}

	return sh.RunV("git", "-C", dir, "push", "origin", "HEAD:refs/heads/"+dataBranch)
}

// Compact squashes data commits older than 90 days into one root commit on a local branch `data-compacted`.
// It never pushes: replacing `data` needs a force push, which the data ruleset blocks, so a maintainer does it by hand.
func (Data) Compact() error {
	if err := sh.RunV("git", "fetch", "origin", dataBranch); err != nil {
		return err
	}

	cutoff, cErr := sh.Output("git", "rev-list", "-1", "--before="+compactAfter, "FETCH_HEAD")

	if cErr != nil {
		return cErr
	}

	if cutoff == "" {
		fmt.Println("no data commits older than " + compactAfter + "; nothing to compact")

		return nil
	}

	head, hErr := replay(cutoff, "", "data: compacted history up to "+cutoff)

	if hErr != nil {
		return hErr
	}

	newer, nErr := sh.Output("git", "rev-list", "--reverse", cutoff+"..FETCH_HEAD")

	if nErr != nil {
		return nErr
	}

	for _, c := range strings.Fields(newer) {
		next, rErr := replay(c, head, "")

		if rErr != nil {
			return rErr
		}

		head = next
	}

	if err := sh.RunV("git", "branch", "--force", dataBranch+"-compacted", head); err != nil {
		return err
	}

	fmt.Println("built " + dataBranch + "-compacted. To publish it: lift force-push protection on the `data` ruleset, run\n  git push --force origin " + dataBranch + "-compacted:" + dataBranch + "\nand restore the ruleset.")

	return nil
}

// replay recreates commit c on top of parent (none for a root commit), keeping its tree, author and dates,
// and its message unless msg is set.
func replay(c string, parent string, msg string) (string, error) {
	meta, mErr := sh.Output("git", "log", "-1", "--format=%an%x00%ae%x00%aI%x00%cI%x00%B", c)

	if mErr != nil {
		return "", mErr
	}

	f := strings.SplitN(meta, "\x00", 5)
	envs := map[string]string{"GIT_AUTHOR_NAME": f[0], "GIT_AUTHOR_EMAIL": f[1], "GIT_AUTHOR_DATE": f[2], "GIT_COMMITTER_NAME": f[0], "GIT_COMMITTER_EMAIL": f[1], "GIT_COMMITTER_DATE": f[3]}
	args := []string{"commit-tree", c + "^{tree}", "-m", f[4]}

	if msg != "" {
		args[3] = msg
	}

	if parent != "" {
		args = append(args, "-p", parent)
	}

	return sh.OutputWith(envs, "git", args...)
}

// fetchData shallow-fetches the data branch into FETCH_HEAD and reports whether it exists.
func fetchData() bool {
	return sh.Run("git", "fetch", "--depth", "1", "origin", "refs/heads/"+dataBranch) == nil
}

// mirror makes dst hold exactly the non-hidden files of src, leaving dst's .git alone.
func mirror(src string, dst string) error {
	entries, rErr := os.ReadDir(dst)

	if rErr != nil {
		return ErrCopy.WithVars(dst, rErr.Error())
	}

	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}

		if err := os.RemoveAll(filepath.Join(dst, e.Name())); err != nil {
			return ErrCopy.WithVars(dst, err.Error())
		}
	}

	return filepath.WalkDir(src, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if strings.HasPrefix(d.Name(), ".") && p != src {
			if d.IsDir() {
				return filepath.SkipDir
			}

			return nil
		}

		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)

		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}

		b, fErr := os.ReadFile(p)

		if fErr != nil {
			return ErrCopy.WithVars(rel, fErr.Error())
		}

		return os.WriteFile(target, b, 0o644)
	})
}
