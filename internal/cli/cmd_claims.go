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

// `kitchen claims` — what the project has attached, and which of it each stage
// reads. A stage gets a resource of its own unless the claim says it shares
// production's, so the writes are that one decision and destroying a resource
// no stage reads any more.
//
// Both halves of the decision ask first. Unsharing moves a running stage onto
// an empty resource, and sharing points it at the data production serves.

func newClaimsCommand(r *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "claims",
		Aliases: []string{"claim"},
		Short:   "The project's attached resources, and what each stage reads",
		Long: strings.TrimSpace(`
List the resources attached to the linked project: its databases, caches,
buckets and volumes, and for each stage whether it reads production's or one of
its own.

A new stage gets a resource of its own, empty. "kitchen claims share" has one
read production's instead, and "kitchen claims unshare" undoes that.`),
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			client, err := r.client()
			if err != nil {
				return err
			}
			project, err := r.projectName()
			if err != nil {
				return err
			}
			ctx, cancel := r.context(commandContext(cmd))
			defer cancel()

			claims, err := client.projectClaims(ctx, project)
			if err != nil {
				return err
			}
			return r.printer().document(list[claim]{Items: claims}, func(s tui.Styles) string {
				return renderClaims(s, claims)
			})
		}),
	}
	cmd.AddCommand(newClaimShareCommand(r), newClaimUnshareCommand(r), newClaimDeleteStageCommand(r))
	return describe(cmd, meta{
		Calls:    []string{"GET /api/v1/claims"},
		Output:   output{Mode: outputDocument, Kind: "claimList"},
		Needs:    needs{Auth: true, Project: true},
		Examples: []example{{"What each stage reads", "kitchen claims --json"}},
	})
}

// claimStageFlags is what all three writes take: the stage, and the answer to
// the question they ask.
type claimStageFlags struct {
	environment string
	yes         bool
}

func (f *claimStageFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.environment, "environment", "e", "", "the stage, as `kitchen environments` names it")
	cmd.Flags().BoolVarP(&f.yes, "yes", "y", false, "do not ask first")
}

func newClaimShareCommand(r *Runtime) *cobra.Command {
	flags := claimStageFlags{}
	cmd := &cobra.Command{
		Use:   "share CLAIM",
		Short: "Have a stage read production's resource",
		Long: strings.TrimSpace(`
Have one stage read the resource production reads, rather than one of its own.

The stage restarts on production's, and what it writes lands in production's
data. A resource it had of its own is kept, so unsharing later goes back to it;
"kitchen claims delete-stage" is what destroys it.`),
		Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			return setClaimStage(commandContext(cmd), r, args[0], true, flags)
		}),
	}
	flags.register(cmd)
	return describe(cmd, meta{
		Calls:  []string{"PUT /api/v1/claims/{name}/stages/{environment}"},
		Output: output{Mode: outputDocument, Kind: "claim"},
		Needs:  needs{Auth: true},
		Examples: []example{
			{"Have staging read production's database", "kitchen claims share shop-db --environment shop-staging --yes --json"},
		},
	})
}

func newClaimUnshareCommand(r *Runtime) *cobra.Command {
	flags := claimStageFlags{}
	cmd := &cobra.Command{
		Use:   "unshare CLAIM",
		Short: "Give a stage a resource of its own",
		Long: strings.TrimSpace(`
Give one stage a resource of its own instead of production's.

The stage keeps reading production's until its own is ready, and then restarts
on it. A new one is empty: nothing of production's is copied into it.`),
		Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			return setClaimStage(commandContext(cmd), r, args[0], false, flags)
		}),
	}
	flags.register(cmd)
	return describe(cmd, meta{
		Calls: []string{"PUT /api/v1/claims/{name}/stages/{environment}"},
		Output: output{Mode: outputDocument, Kind: "claim",
			Note: "answered before the resource exists: the stage's `reads` turns from production to own when it does"},
		Needs: needs{Auth: true},
		Examples: []example{
			{"Give staging its own database", "kitchen claims unshare shop-db --environment shop-staging --yes --json"},
		},
	})
}

func newClaimDeleteStageCommand(r *Runtime) *cobra.Command {
	flags := claimStageFlags{}
	cmd := &cobra.Command{
		Use:   "delete-stage CLAIM",
		Short: "Destroy the resource a stage had of its own, with its data",
		Long: strings.TrimSpace(`
Destroy the resource one stage had of its own, and the data on it. There is no
undo.

It is refused while the stage reads it: share production's with the stage
first. Production's own resource is never touched.`),
		Args: cobra.ExactArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			return deleteClaimStage(commandContext(cmd), r, args[0], flags)
		}),
	}
	flags.register(cmd)
	return describe(cmd, meta{
		Calls:  []string{"DELETE /api/v1/claims/{name}/stages/{environment}"},
		Output: output{Mode: outputDocument, Kind: "claim"},
		Needs:  needs{Auth: true},
		Examples: []example{
			{"Destroy what staging used to read", "kitchen claims delete-stage shop-db --environment shop-staging --yes --json"},
		},
	})
}

func (f claimStageFlags) named() error {
	if f.environment != "" {
		return nil
	}
	return fail(codeUsage, "--environment names the stage").
		withHint("`kitchen claims` lists what each stage reads")
}

func setClaimStage(parent context.Context, r *Runtime, name string, shared bool, flags claimStageFlags) error {
	if err := flags.named(); err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	question := fmt.Sprintf("Move %s off production's %s and onto one of its own, which starts empty?",
		flags.environment, name)
	said := fmt.Sprintf("%s gets its own %s, and restarts on it once it is ready\n", flags.environment, name)
	if shared {
		question = fmt.Sprintf("Have %s read and write production's %s?", flags.environment, name)
		said = fmt.Sprintf("%s shares production's %s\n", flags.environment, name)
	}
	if err := confirm(r, question, flags.yes); err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()
	answer, err := client.setClaimStage(ctx, name, flags.environment, shared)
	if err != nil {
		return err
	}
	return r.printer().document(answer, func(tui.Styles) string { return said })
}

func deleteClaimStage(parent context.Context, r *Runtime, name string, flags claimStageFlags) error {
	if err := flags.named(); err != nil {
		return err
	}
	client, err := r.client()
	if err != nil {
		return err
	}
	if err := confirm(r, fmt.Sprintf("Destroy the %s that %s had of its own, and its data? There is no undo.",
		name, flags.environment), flags.yes); err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()
	answer, err := client.deleteClaimStage(ctx, name, flags.environment)
	if err != nil {
		return err
	}
	return r.printer().document(answer, func(tui.Styles) string {
		return fmt.Sprintf("Deleting the %s %s had of its own\n", name, flags.environment)
	})
}

func renderClaims(s tui.Styles, claims []claim) string {
	if len(claims) == 0 {
		return "Nothing is attached to this project.\n"
	}
	rows := make([][]string, 0, len(claims))
	for _, c := range claims {
		rows = append(rows, []string{c.Name, c.Type, s.Phase(c.Phase), describeClaimStages(c.Stages)})
	}
	return s.Table([]string{"NAME", "TYPE", "PHASE", "STAGES"}, rows)
}

func describeClaimStages(stages []claimStage) string {
	said := make([]string, 0, len(stages))
	for _, stage := range stages {
		reads := "its own"
		switch stage.Reads {
		case "production":
			reads = "production's"
			if !stage.Shared {
				reads = "production's until its own is ready"
			}
		case "productionReadOnly":
			reads = "production's, read-only"
		case "nothing":
			reads = "nothing yet"
			if stage.Removed {
				reads = "no longer a stage, its own is kept"
			}
		}
		said = append(said, stage.Environment+": "+reads)
	}
	return strings.Join(said, ", ")
}
