package main

import (
	"errors"
	"os"
	"os/exec"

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
// Not without file locks, and not for an enrolled subfolder: the hook's root is
// the whole git working tree, so a build that is allowed to finish would put all
// of it into the subfolder's enrollment. When git cannot tell, it might be one.
func backgroundBuilds(repo *snapshot.Repo) bool {
	if !store.CanLock {
		return false
	}
	root := repo.EffectiveSourceRoot()
	b, err := os.Stat(root)
	if err != nil {
		return false
	}
	top, err := gitutil.TopLevel(root)
	if err != nil {
		// 128 is git's own refusal: not in a working tree, so not a subfolder of
		// one. A timeout or a failure to run git is no answer.
		var exit *exec.ExitError
		return errors.As(err, &exit) && exit.ExitCode() == 128
	}
	a, err := os.Stat(top)
	return err == nil && os.SameFile(a, b)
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
