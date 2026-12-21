/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
	"github.com/Bermos/Kitchen/internal/audit"
)

// A commit built again (#660).
//
// A build's Release is named after its commit, which is what makes two builds
// of one commit converge on one Release — and a Release is immutable. Taken
// together, those used to mean that the second build of a commit pushed an
// image nothing referenced: the Release kept the first build's digest and
// settings, every environment stayed on it, and the build read as a success.
// A rerun after a changed build secret, a production build of a commit
// already built for a preview, and a rebuild of a commit whose image the
// registry no longer holds all changed nothing that ran.
//
// So a rebuild deploys this commit as built now, with today's settings. The
// Release already there is reused when it freezes exactly that — the same
// images, the same strategy, the same configuration snapshot — and otherwise
// the build cuts a Release of its own beside it, named after the commit plus
// a fingerprint of what it freezes. Nothing changes where nothing changed.

// rebuildInfix separates a rebuilt Release's name from the fingerprint of
// what it freezes. It is a fingerprint rather than the build's name for the
// reason the redeploy's `-cfg-` is: two builds of one commit that freeze the
// same content are one Release, and a name still identifies one snapshot.
const rebuildInfix = "-b-"

// minRebuildCommitLength is the shortest the commit's hex is cut to before
// the project's name gives way instead: seven characters is what git itself
// abbreviates a commit to, and a name with less reads as no commit at all.
const minRebuildCommitLength = 7

// rebuildContent is what a rebuilt Release's identity is computed over: its
// spec without the build that made it. Two builds that froze the same images
// and the same settings made the same Release, whichever of them ran.
func rebuildContent(spec kitchenv1alpha1.ReleaseSpec) kitchenv1alpha1.ReleaseSpec {
	spec.BuildRef = kitchenv1alpha1.LocalObjectReference{}
	return spec
}

// sameContent is whether two release specs freeze the same thing, the build
// that made them aside. It compares their encodings, which is exactly what
// the fingerprint is taken over, so the two can never disagree about it.
func sameContent(a, b kitchenv1alpha1.ReleaseSpec) (bool, error) {
	encodedA, err := json.Marshal(rebuildContent(a))
	if err != nil {
		return false, fmt.Errorf("comparing releases: %w", err)
	}
	encodedB, err := json.Marshal(rebuildContent(b))
	if err != nil {
		return false, fmt.Errorf("comparing releases: %w", err)
	}
	return bytes.Equal(encodedA, encodedB), nil
}

// RebuiltReleaseName names the Release a build cuts when its commit's Release
// already freezes something else: the commit's name plus a fingerprint of
// the content, fitted to the length a label value may hold.
//
// The commit is hashed into the fingerprint as well as spelled in the name,
// so that a name whose commit had to be shortened still cannot be another
// commit's. What gives way to the length is the commit's hex first, down to
// git's own abbreviation, and only then the project's name.
func RebuiltReleaseName(projectName, sha string, spec kitchenv1alpha1.ReleaseSpec) (string, error) {
	fingerprint, err := releaseFingerprint(rebuildContent(spec), sha+"\x00")
	if err != nil {
		return "", err
	}
	suffix := rebuildInfix + fingerprint
	commit := shortSHA(sha)
	prefix := projectName + "-rel-"
	if room := maxReleaseNameLength - len(prefix) - len(suffix); room < len(commit) {
		keep := max(room, minRebuildCommitLength)
		commit = commit[:min(keep, len(commit))]
		if over := len(prefix) + len(commit) + len(suffix) - maxReleaseNameLength; over > 0 {
			prefix = strings.TrimRight(projectName[:max(len(projectName)-over, 0)], "-") + "-rel-"
		}
	}
	return prefix + commit + suffix, nil
}

// releaseFor decides which Release a successful build is deployed as, given
// the one it would cut under its commit's name: that one when it does not
// exist yet or freezes the same content, the rebuilt one when the commit's
// Release freezes other content. It reports whether the Release it names
// exists, which tells the caller there is nothing to create.
//
// Both reads go to the API server rather than the cache. Two builds of one
// commit finishing back to back is the ordinary case for this code, and a
// cache that has not yet seen the first one's Release would send the second
// to the commit's name — where a create that finds it taken would route a
// Release nobody compared.
//
// The rebuilt name is looked up before the commit's name is taken for a
// missing one, so that a commit whose first Release retention has pruned does
// not cut a second Release of what a rebuilt one already freezes.
func (r *BuildReconciler) releaseFor(
	ctx context.Context,
	release *kitchenv1alpha1.Release,
	projectName, sha string,
) (string, bool, error) {
	commitName := releaseName(projectName, sha)
	commitRelease, err := r.existingRelease(ctx, release.Namespace, commitName)
	if err != nil {
		return "", false, err
	}
	if commitRelease != nil {
		same, err := sameContent(commitRelease.Spec, release.Spec)
		if err != nil || same {
			return commitName, same, err
		}
	}

	rebuiltName, err := RebuiltReleaseName(projectName, sha, release.Spec)
	if err != nil {
		return "", false, err
	}
	rebuilt, err := r.existingRelease(ctx, release.Namespace, rebuiltName)
	if err != nil {
		return "", false, err
	}
	switch {
	case rebuilt != nil:
		same, err := sameContent(rebuilt.Spec, release.Spec)
		if err != nil {
			return "", false, err
		}
		if !same {
			return "", false, fmt.Errorf("release %s already exists and freezes something other than build %s's",
				rebuiltName, release.Spec.BuildRef.Name)
		}
		return rebuiltName, true, nil
	case commitRelease == nil:
		return commitName, false, nil
	default:
		return rebuiltName, false, nil
	}
}

// existingRelease reads one Release from the API server, answering nil for
// one that is not there.
func (r *BuildReconciler) existingRelease(
	ctx context.Context,
	namespace, name string,
) (*kitchenv1alpha1.Release, error) {
	var reader client.Reader = r.Client
	if r.APIReader != nil {
		reader = r.APIReader
	}
	release := &kitchenv1alpha1.Release{}
	err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, release)
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return release, nil
}

// outcomeAlreadyExisted is the outcome a creation record's correction names:
// the create was attempted and not performed, because the Release was there.
const outcomeAlreadyExisted = "already-existed"

// cutRelease makes sure the Release this build is deployed as exists, and
// answers its name. A create that finds the name taken means another build of
// the same commit got there between the read and the write; the decision is
// then taken again against what that build wrote, so that what is routed is
// always a Release whose content was compared.
//
// `created` is the audit record of a creation, written before each create as
// everywhere else. The audit log is evidence, so a create that lost that race
// is followed by a record saying it was not performed: without it the log
// would say this build produced a Release that another build produced, with
// an image it does not hold.
func (r *BuildReconciler) cutRelease(
	ctx context.Context,
	release *kitchenv1alpha1.Release,
	projectName, sha string,
	created audit.Transition,
	record func(audit.Transition) error,
) (string, error) {
	commitName := releaseName(projectName, sha)
	const attempts = 3
	for range attempts {
		name, exists, err := r.releaseFor(ctx, release, projectName, sha)
		if err != nil {
			return "", err
		}
		release.Name = name
		if exists {
			return name, nil
		}
		attempt := created
		attempt.Object = release
		attempt.Details = maps.Clone(created.Details)
		if attempt.Details == nil {
			attempt.Details = map[string]any{}
		}
		if name != commitName {
			attempt.Details["commitRelease"] = commitName
		}
		if err := record(attempt); err != nil {
			return "", err
		}
		err = r.Create(ctx, release)
		if err == nil {
			return name, nil
		}
		if !apierrors.IsAlreadyExists(err) {
			return "", err
		}
		if err := record(notCreated(attempt, name)); err != nil {
			return "", err
		}
		release.ResourceVersion = ""
	}
	return "", fmt.Errorf("release %s was created by another build each time this one tried to cut it", release.Name)
}

// notCreated corrects a creation record whose create was not performed: the
// Release was already there, written by another build of the same commit.
func notCreated(attempt audit.Transition, name string) audit.Transition {
	correction := attempt
	correction.Operation = ""
	correction.To = ""
	correction.Details = maps.Clone(attempt.Details)
	correction.Details["outcome"] = outcomeAlreadyExisted
	correction.Reason = fmt.Sprintf("release %s was not created: it already existed, written by another build "+
		"of the same commit, and this build's release is decided again against it", name)
	return correction
}
