package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/inth3shadows/runecho/internal/gitutil"
	"github.com/inth3shadows/runecho/internal/indexbuild"
	"github.com/inth3shadows/runecho/internal/ir"
	"github.com/inth3shadows/runecho/internal/snapshot"
	"github.com/inth3shadows/runecho/internal/store"
	"github.com/inth3shadows/runecho/internal/version"
)

const buildIndexFlag = "build-index"

// startBuild starts a background build of root's index for the enrolled repo.
// Replaced in tests, where os.Executable is the test binary.
var startBuild = startDetachedBuild

// backgroundBuilds reports whether repo's indexes may be built outside the hook.
// Not without file locks. Not for an enrolled subfolder: the hook's root is the
// whole git working tree, so a build that is allowed to finish would put all of
// it into the subfolder's enrollment. Not for a capped enrollment either, which a
// build would index past its cap. Those keep the build inside the hook.
func backgroundBuilds(repo *snapshot.Repo) bool {
	if !store.CanLock || repo.FileCap > 0 {
		return false
	}
	// The enrolled folder may be gone: a removed worktree, whose siblings still
	// use the enrollment, or a subfolder missing from the current branch. Its
	// parent tells them apart. With the parent gone as well, perhaps a subfolder
	// of a removed worktree, nothing does.
	root := repo.EffectiveSourceRoot()
	dir := root
	fi, err := os.Stat(dir)
	missing := errors.Is(err, os.ErrNotExist)
	if missing {
		dir = filepath.Dir(root)
		fi, err = os.Stat(dir)
	}
	if err != nil || !fi.IsDir() {
		return false
	}
	top, err := gitutil.TopLevel(dir)
	if err != nil {
		// 128 is git's own refusal: not in a working tree, so not a subfolder of
		// one. A timeout or a failure to run git is no answer.
		var exit *exec.ExitError
		return errors.As(err, &exit) && exit.ExitCode() == 128
	}
	a, errA := os.Stat(top)
	b, errB := os.Stat(root)
	return !missing && errA == nil && errB == nil && os.SameFile(a, b)
}

// runBuildIndex is the background build. It has no terminal and nobody waits for
// it: the result is in its state file, and in the decision log under
// RUNECHO_DEBUG=1.
func runBuildIndex(root, repoName string) int {
	dir, err := runechoDir()
	if err != nil {
		return 0
	}
	limit, _ := ir.ParseTimeout(os.Getenv(ir.TimeoutEnv)) // invalid: the defaults
	result := indexbuild.Run(indexbuild.Options{
		StoreDir: dir, Repo: repoName, Root: root, Release: version.Version, Limit: limit,
	})
	e6debug(root, "build-"+string(result))
	return 0
}
