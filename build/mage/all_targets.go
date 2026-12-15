package mage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/magefile/mage/mg"
	"github.com/magefile/mage/sh"
	"github.com/smoxy-io/goSDK/util/errors"
)

// spdx must appear in every source file.
const spdx = "SPDX-License-Identifier: AGPL-3.0-or-later"

var (
	ErrUnformatted = errors.New("files need gofmt:\n%s")
	ErrNoNotice    = errors.New("files lack the AGPL notice (%s):\n%s")
)

// Test runs the Go tests. They never touch the network.
func Test() error {
	return sh.RunV("go", "test", "./...", "-cover")
}

// Lint checks formatting, go vet and the licence notice on every source file.
func Lint() error {
	out, fErr := sh.Output("gofmt", "-l", ".")

	if fErr != nil {
		return fErr
	}

	if out != "" {
		return ErrUnformatted.WithVars(out)
	}

	if err := sh.RunV("go", "vet", "./..."); err != nil {
		return err
	}

	return checkNotices()
}

// Fmt formats the Go code.
func Fmt() error {
	return sh.RunV("gofmt", "-w", ".")
}

// Tidy runs go mod tidy on the main and tools modules.
func Tidy() error {
	if err := sh.RunV("go", "mod", "tidy"); err != nil {
		return err
	}

	return sh.RunV("go", "mod", "tidy", "-modfile=tools/go.mod")
}

// All runs every check CI runs.
func All() {
	mg.SerialDeps(Lint, Proto.Lint, Proto.Breaking, Validate.Generated, Test, Validate.Fixtures)
}

func checkNotices() error {
	var missing []string

	wErr := filepath.WalkDir(".", func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if d.IsDir() && (strings.HasPrefix(d.Name(), ".") && p != "." || d.Name() == "node_modules" || p == "build/data" || p == "build/site" || p == "build/publish" || p == "build/fixtures") {
			return filepath.SkipDir
		}

		ext := filepath.Ext(p)

		if d.IsDir() || (ext != ".go" && ext != ".proto" && ext != ".mjs" && ext != ".tmpl") {
			return nil
		}

		b, rErr := os.ReadFile(p)

		if rErr != nil {
			return rErr
		}

		if !strings.Contains(string(b), spdx) {
			missing = append(missing, p)
		}

		return nil
	})

	if wErr != nil {
		return wErr
	}

	if len(missing) > 0 {
		return ErrNoNotice.WithVars(spdx, strings.Join(missing, "\n"))
	}

	fmt.Println("licence notices ok")

	return nil
}
