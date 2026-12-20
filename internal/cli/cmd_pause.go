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

package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Bermos/Kitchen/internal/cli/tui"
)

// `kitchen pause` and `kitchen resume` — a preview taken off the air without
// being torn down, and brought back (#656).
//
// The platform pauses a preview nobody has pushed to for a week on its own.
// These are the same state reached from a terminal, and the way back from
// either. They name the preview outright rather than defaulting to anything:
// only a preview can be paused, and a project has as many of them as it has
// open pull requests, so there is no default that would be right.
//
// Pausing asks first, like redeploy does, because it takes a URL somebody may
// be looking at off the air. Resuming does not: it only ever brings something
// back.

func newPauseCommand(r *Runtime) *cobra.Command {
	var (
		environmentName string
		yes             bool
	)

	cmd := &cobra.Command{
		Use:   "pause",
		Short: "Take a preview off the air without tearing it down",
		Long: strings.TrimSpace(`
Pause a preview environment: its web process and workers go to zero, its
scheduled jobs are suspended and its dedicated backing services are parked.
Nothing is deleted, so resuming is a scale-up while its release exists.

A paused preview no longer keeps its release from release retention, so a
quiet pull request stops holding an old release forever. Resuming one whose
release was pruned builds the pull request's head again.

A new commit on the pull request resumes it, and so does ` + "`kitchen resume`" + `.
The platform also pauses a preview nothing has been deployed to for its
configured period (seven days unless an operator changed it).

Only a preview can be paused.`),
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			return pausePreview(commandContext(cmd), r, environmentName, yes)
		}),
	}

	cmd.Flags().StringVarP(&environmentName, "environment", "e", "", "the preview to pause")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask first")

	return describe(cmd, meta{
		Calls: []string{
			"GET /api/v1/environments/{name}",
			"POST /api/v1/environments/{name}/pause",
		},
		Output: output{Mode: outputDocument, Kind: "paused",
			Note: "the preview that is pausing, answered 202. The scale-down is the platform's, " +
				"and `kitchen status` shows the phase reach Paused"},
		Needs: needs{Auth: true},
		Examples: []example{
			{"Pause a preview", "kitchen pause --environment shop-pr-42 --yes --json"},
		},
	})
}

func newResumeCommand(r *Runtime) *cobra.Command {
	var environmentName string

	cmd := &cobra.Command{
		Use:   "resume",
		Short: "Bring a paused preview back",
		Long: strings.TrimSpace(`
Resume a paused preview environment, or a preview whose release is gone.

While the release it was paused on still exists, resuming is a scale-up: its
workloads come back exactly as they were. A paused preview no longer keeps its
release from release retention, though, so it may have been pruned; then
resuming builds the pull request's head again, and the preview comes back when
that build deploys. The answer says which of the two happened: outcome is
scaleUp or rebuild, and a rebuild names the build ("kitchen logs --build"
follows it).

A preview that is not paused but whose release has been pruned anyway — a
resume that raced the prune — is resumed the same way, by the rebuild.`),
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			return resumePreview(commandContext(cmd), r, environmentName)
		}),
	}

	cmd.Flags().StringVarP(&environmentName, "environment", "e", "", "the preview to resume")

	return describe(cmd, meta{
		Calls: []string{
			"POST /api/v1/environments/{name}/resume",
		},
		Output: output{Mode: outputDocument, Kind: "paused",
			Note: "answered 202. `outcome` is scaleUp when the release was still there, rebuild when " +
				"it had been pruned and `build` names the build that brings the preview back"},
		Needs: needs{Auth: true},
		Examples: []example{
			{"Resume a preview", "kitchen resume --environment shop-pr-42 --json"},
		},
	})
}

// namedPreview refuses a pause or resume that names no preview. There is no
// default to fall back to: a project has a preview per open pull request.
func namedPreview(verb, environmentName string) error {
	if environmentName != "" {
		return nil
	}
	return failf(codeUsage, "--environment names the preview to %s", verb).
		withHint("`kitchen status` lists the project's previews")
}

func pausePreview(parent context.Context, r *Runtime, environmentName string, yes bool) error {
	if err := namedPreview("pause", environmentName); err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()

	current, err := client.environment(ctx, environmentName)
	if err != nil {
		return err
	}
	if current.Type != "" && current.Type != "preview" {
		return failf(codeUsage, "%s is a %s environment, and only a preview can be paused",
			environmentName, current.Type).
			withHint("`kitchen status` lists the project's previews")
	}
	if current.Paused != nil {
		return failf(codeConflict, "%s is already paused", environmentName).
			withHint("`kitchen resume --environment " + environmentName + "` brings it back")
	}
	if err := confirm(r, fmt.Sprintf(
		"Pause %s — stop its workloads and stop keeping its release? A new commit or `kitchen resume` brings it back.",
		environmentName), yes); err != nil {
		return err
	}

	answer, err := client.pauseEnvironment(ctx, environmentName)
	if err != nil {
		return err
	}
	return r.printer().document(answer, func(s tui.Styles) string {
		return fmt.Sprintf("%s %s (`kitchen resume --environment %s` brings it back)\n",
			s.OK.Render("Pausing"), s.Title.Render(answer.Environment), answer.Environment)
	})
}

func resumePreview(parent context.Context, r *Runtime, environmentName string) error {
	if err := namedPreview("resume", environmentName); err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()

	answer, err := client.resumeEnvironment(ctx, environmentName)
	if err != nil {
		return err
	}
	return r.printer().document(answer, func(s tui.Styles) string {
		if answer.Outcome == resumeRebuild {
			return fmt.Sprintf("%s %s: its release was pruned, so build %s rebuilds the pull request "+
				"and resumes it when it deploys (`kitchen logs --build %s` follows it)\n",
				s.OK.Render("Resuming"), s.Title.Render(answer.Environment),
				s.Accent.Render(answer.Build), answer.Build)
		}
		return fmt.Sprintf("%s %s on %s\n",
			s.OK.Render("Resuming"), s.Title.Render(answer.Environment), s.Accent.Render(answer.Release))
	})
}
