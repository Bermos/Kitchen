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
	"fmt"
	"slices"
	"strings"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

// reasonEnvironmentValueMissing is an environment refusing a release that was
// cut before one of its own values was set.
const reasonEnvironmentValueMissing = "EnvironmentValueMissing"

// checkEnvironmentValues refuses to move an environment onto a release that
// predates a value the project now sets for that environment.
//
// A release freezes its variables, so one cut before `DATABASE_URL` had an
// entry for staging carries production's alone — and rolling staging back to
// it would run that release's migrations against production's database. The
// value is not taken from the project instead: a release whose configuration
// depends on when it is deployed is not a release. A redeploy cuts one that
// carries it.
//
// Two releases pass that might look as though they should not. The one the
// environment already runs does, because setting a value must not take a
// working environment down; it lands on the next deploy, like every variable.
// And one that does not carry the variable at all does, because there is
// nothing there to fall back to.
func checkEnvironmentValues(
	project *kitchenv1alpha1.Project,
	env *kitchenv1alpha1.Environment,
	release *kitchenv1alpha1.Release,
) error {
	if env.Spec.Type == kitchenv1alpha1.EnvironmentPreview || env.Status.ObservedRelease == release.Name {
		return nil
	}
	var missing []string
	for _, frozen := range release.Spec.ConfigSnapshot.Env {
		if frozen.HasEnvironment(env.Name) {
			continue
		}
		if slices.ContainsFunc(project.Spec.Env, func(v kitchenv1alpha1.EnvVar) bool {
			return v.Name == frozen.Name && v.HasEnvironment(env.Name)
		}) {
			missing = append(missing, frozen.Name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf(
		"release %s was made before %s had a value of its own for %s, so deploying it would use the value "+
			"other environments get. Redeploy this environment to make a release with today's settings",
		release.Name, env.Name, strings.Join(missing, ", "))
}
