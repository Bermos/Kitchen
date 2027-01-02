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
	"bufio"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Bermos/Kitchen/internal/cli/tui"
)

// `kitchen env` — a project's environment variables.
//
// Three things about the API shape this whole command, and all three are
// deliberate (docs/API.md, "Changing a project's environment variables"):
//
//   - **A literal is readable; what a variable points at is not** (#598). A
//     `value` or a `previewValue` is cleartext the project typed, and
//     `GET /projects/{name}/env` answers it to the role that may replace it.
//     A `fromSecret` or a `fromClaim` comes back as the reference it names and
//     is never resolved, so there is still no way here to read a secret — and
//     still no `env pull` that writes a .env file, because a copy of a
//     project's whole configuration on disk is not what asking after one
//     variable is.
//   - **Asking for the values is a separate act.** They ride a route of their
//     own, the read is recorded wherever the installation keeps an audit log,
//     and a terminal keeps what it was shown — in scrollback, and in a CI
//     job's log. So `env list` prints names and presence, and `--values` is
//     what asks for the rest, on the table and under `--json` alike.
//   - **The write replaces the whole list**, and a variable whose `value` the
//     request leaves out keeps the one it already has. That is what makes a
//     one-variable change possible without reading any values: the CLI sends
//     every variable back by name, and a value only for the ones it is
//     changing.
//
// Which means `env set` and `env rm` are the same request with a different
// list. They read the viewer's list and never the values one, so neither of
// them can leak or lose a value it never saw.

// emptyValue is what the VALUE column says for a variable that has a name and
// nothing in it — which is a thing somebody can set on purpose, and different
// from a variable whose value this command did not ask for.
const emptyValue = "empty"

func newEnvCommand(r *Runtime) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "env",
		Short: "Read and change a project's environment variables",
		Long: strings.TrimSpace(`
A project's environment variables: what is set, and setting or removing one.

A variable's own value is a literal the project typed, and "kitchen env list
--values" reads it back. What a variable *points at* is not: a variable reading
a secret or a resource claim answers with the reference it names, never with
what is behind it.

Variables land in the next release's snapshot. What is already running keeps
the configuration it was released with until the next deploy.`),
	}
	cmd.AddCommand(newEnvListCommand(r), newEnvSetCommand(r), newEnvRemoveCommand(r))

	return describe(cmd, meta{
		Output:   output{Mode: outputNone},
		Needs:    needs{},
		Examples: []example{{"What is set", "kitchen env list --json"}},
	})
}

func newEnvListCommand(r *Runtime) *cobra.Command {
	var values bool

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "What variables the project has, and whether each has a value",
		Long: strings.TrimSpace(`
List the project's environment variables.

Each one says whether it has a value (set), whether it has a different one in
previews (previewSet), which Secret or resource claim it reads instead, and
which environments have a value of their own (environments).

--values asks for the literals as well. It is a separate request, to a route
that wants developer where this one wants viewer, and where the installation
keeps an audit log the platform records the read. A variable reading a secret
or a resource claim is unaffected: it answers with the reference it names and
never with what is behind it.`),
		Args: cobra.NoArgs,
		RunE: run(func(cmd *cobra.Command, _ []string) error {
			return listEnv(commandContext(cmd), r, values)
		}),
	}
	cmd.Flags().BoolVar(&values, "values", false,
		"read each variable's own value as well — recorded where the installation keeps an "+
			"audit log, and never a secret's")

	return describe(cmd, meta{
		Calls:  []string{"GET /api/v1/projects/{name}", "GET /api/v1/projects/{name}/env"},
		Output: output{Mode: outputDocument, Kind: "envVarList"},
		Needs:  needs{Auth: true, Project: true},
		Examples: []example{
			{"What is set", "kitchen env list --json"},
			{"What each one holds", "kitchen env list --values --json"},
		},
	})
}

// listEnv reads the list, from one route or the other.
//
// Which route is called is the whole of the difference: nothing filters a
// value out after the fact, because a value the CLI never asked for is one the
// platform never sent.
func listEnv(parent context.Context, r *Runtime, values bool) error {
	client, err := r.client()
	if err != nil {
		return err
	}
	name, err := r.projectName()
	if err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()

	var items []envVar
	if values {
		items, err = client.projectEnv(ctx, name)
	} else {
		var found *project
		if found, err = client.project(ctx, name); found != nil {
			items = found.Env
		}
	}
	if err != nil {
		return err
	}
	return printEnvList(r, items, values)
}

func newEnvSetCommand(r *Runtime) *cobra.Command {
	var (
		previews   []string
		fromSecret []string
		fromClaim  []string
		fromFile   string
		inEnv      string
	)

	cmd := &cobra.Command{
		Use:   "set [NAME=VALUE ...]",
		Short: "Set variables, keeping every other one as it is",
		Long: strings.TrimSpace(`
Set one or more environment variables on the project.

Every other variable keeps the value it has: the API's write replaces the whole
list, and this command sends the rest back by name alone, which it can do
because a variable whose value is left out keeps the one it already has. So
nothing here has to read a value in order to change a different variable.

  kitchen env set DATABASE_POOL=10 LOG_LEVEL=debug
  kitchen env set API_URL=https://api.example.com --preview API_URL=https://api.invalid
  kitchen env set --from-secret API_KEY=kitchen-project-secrets:shop-api-key
  kitchen env set --from-claim DATABASE_URL=shop-db:url
  kitchen env set --from-file .env

--environment sets what one environment reads instead, and leaves what every
other one reads alone. It takes an environment's name as "kitchen environments"
prints it, or one the pipeline names that nothing has deployed into yet:

  kitchen env set --environment shop-staging --from-claim DATABASE_URL=shop-staging-db:url

A name with no value clears it: "kitchen env set LOG_LEVEL=" leaves the
variable in place with nothing in it.`),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			return setEnv(commandContext(cmd), r, envWrites{
				assignments: args, previews: previews,
				secrets: fromSecret, claims: fromClaim, file: fromFile, environment: inEnv,
			})
		}),
	}

	flags := cmd.Flags()
	flags.StringArrayVar(&previews, "preview", nil,
		"NAME=VALUE for the value previews get instead, repeatable")
	flags.StringArrayVar(&fromSecret, "from-secret", nil,
		"NAME=secret:key — point a variable at a Secret in the project's namespace, repeatable")
	flags.StringArrayVar(&fromClaim, "from-claim", nil,
		"NAME=claim:key — point a variable at a resource claim's binding, repeatable")
	flags.StringVar(&fromFile, "from-file", "",
		"read NAME=VALUE lines from a file, - for stdin. Blank lines and # comments are skipped")
	flags.StringVar(&inEnv, "environment", "",
		"set what this one environment reads, rather than the variable every environment shares")

	return describe(cmd, meta{
		Calls:  []string{"GET /api/v1/projects/{name}", "PATCH /api/v1/projects/{name}/env"},
		Output: output{Mode: outputDocument, Kind: "envVarList", Note: "the project's whole variable list after the write"},
		Needs:  needs{Auth: true, Project: true},
		Examples: []example{
			{"Set two variables", "kitchen env set LOG_LEVEL=debug DATABASE_POOL=10 --json"},
			{"Set one, with a different value in previews",
				"kitchen env set API_URL=https://api.example.com --preview API_URL=https://api.invalid --json"},
			{"Read a whole file of them", "kitchen env set --from-file .env --json"},
			{"Give staging a database of its own",
				"kitchen env set --environment shop-staging --from-claim DATABASE_URL=shop-staging-db:url --json"},
			{"Point one at a Secret", "kitchen env set --from-secret API_KEY=kitchen-project-secrets:shop-api-key --json"},
		},
	})
}

func newEnvRemoveCommand(r *Runtime) *cobra.Command {
	var (
		yes   bool
		inEnv string
	)

	cmd := &cobra.Command{
		Use:     "rm NAME [NAME ...]",
		Aliases: []string{"remove", "unset"},
		Short:   "Take variables off the project",
		Long: strings.TrimSpace(`
Remove environment variables from the project.

Removing one drops whatever it held; "kitchen env list --values" is how to see
what that is first, and it is a removal either way. A name the project does not
have is a failure rather than a silent success, so a typo cannot read as a
removal.

--environment removes only what that one environment reads, which puts it back
on the value every other environment gets.`),
		Args: cobra.MinimumNArgs(1),
		RunE: run(func(cmd *cobra.Command, args []string) error {
			return removeEnv(commandContext(cmd), r, args, inEnv, yes)
		}),
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask first")
	cmd.Flags().StringVar(&inEnv, "environment", "",
		"remove only this environment's own value, leaving the variable in place")

	return describe(cmd, meta{
		Calls:  []string{"GET /api/v1/projects/{name}", "PATCH /api/v1/projects/{name}/env"},
		Output: output{Mode: outputDocument, Kind: "envVarList"},
		Needs:  needs{Auth: true, Project: true},
		Examples: []example{
			{"Remove one, without being asked", "kitchen env rm LOG_LEVEL --yes --json"},
		},
	})
}

// envWrites is what `env set` was asked to change.
type envWrites struct {
	assignments []string
	previews    []string
	secrets     []string
	claims      []string
	file        string
	environment string
}

func setEnv(parent context.Context, r *Runtime, writes envWrites) error {
	client, err := r.client()
	if err != nil {
		return err
	}
	name, err := r.projectName()
	if err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()

	if writes.environment != "" && len(writes.previews) > 0 {
		return fail(codeUsage, "--preview and --environment do not go together").
			withHint("previews share one value and are not named; set the two in two commands")
	}

	// changes is what this command is changing, by variable name. Everything
	// else on the project is sent back by name alone.
	changes := map[string]*envVarWrite{}
	touch := func(variable string) (*envVarWrite, error) {
		if variable == "" {
			return nil, fail(codeUsage, "a variable with no name")
		}
		if existing, ok := changes[variable]; ok {
			return existing, nil
		}
		created := &envVarWrite{Name: variable}
		changes[variable] = created
		return created, nil
	}

	if writes.file != "" {
		fromFile, err := readAssignments(r, writes.file)
		if err != nil {
			return err
		}
		writes.assignments = append(fromFile, writes.assignments...)
	}

	for _, assignment := range writes.assignments {
		variable, value, hasValue := strings.Cut(assignment, "=")
		variable = strings.TrimSpace(variable)
		target, err := touch(variable)
		if err != nil {
			return err
		}
		if hasValue {
			target.Value = &value
		}
	}
	for _, assignment := range writes.previews {
		variable, value, hasValue := strings.Cut(assignment, "=")
		if !hasValue {
			return failf(codeUsage, "--preview %q is not NAME=VALUE", assignment)
		}
		target, err := touch(strings.TrimSpace(variable))
		if err != nil {
			return err
		}
		target.PreviewValue = &value
	}
	if err := referenceEnv(writes.secrets, "--from-secret", touch, func(w *envVarWrite, ref *keyRef) {
		w.FromSecret = ref
	}); err != nil {
		return err
	}
	if err := referenceEnv(writes.claims, "--from-claim", touch, func(w *envVarWrite, ref *keyRef) {
		w.FromClaim = ref
	}); err != nil {
		return err
	}

	if len(changes) == 0 {
		return fail(codeUsage, "nothing to set").
			withHint("pass NAME=VALUE, --from-secret, --from-claim or --from-file")
	}

	found, err := client.project(ctx, name)
	if err != nil {
		return err
	}
	if writes.environment != "" {
		changes = inEnvironment(writes.environment, found.Env, changes)
	}
	updated, err := client.setEnv(ctx, name, mergeEnv(found.Env, changes))
	if err != nil {
		return err
	}
	return printEnv(r, updated)
}

// inEnvironment turns what was asked for into what one environment reads: each
// variable goes back as it is, with that environment's entry replaced and every
// other environment's kept by name.
func inEnvironment(environment string, existing []envVar, changes map[string]*envVarWrite) map[string]*envVarWrite {
	out := make(map[string]*envVarWrite, len(changes))
	for name, change := range changes {
		whole := envVarWrite{Name: name}
		var entries []environmentEnvVarWrite
		if at := slices.IndexFunc(existing, func(v envVar) bool { return v.Name == name }); at >= 0 {
			whole = keepEnv(existing[at])
			entries = keepEnvironments(existing[at], environment)
		}
		entries = append(entries, environmentEnvVarWrite{
			Name: environment, Value: change.Value, FromSecret: change.FromSecret, FromClaim: change.FromClaim,
		})
		whole.Environments = &entries
		out[name] = &whole
	}
	return out
}

// keepEnvironments is a variable's entries for every environment but one, by
// name alone, which is what keeps each as the platform holds it.
func keepEnvironments(variable envVar, except string) []environmentEnvVarWrite {
	out := make([]environmentEnvVarWrite, 0, len(variable.Environments)+1)
	for _, own := range variable.Environments {
		if own.Name != except {
			out = append(out, environmentEnvVarWrite{Name: own.Name})
		}
	}
	return out
}

// referenceEnv reads the NAME=object:key form both reference flags take.
func referenceEnv(
	values []string,
	flag string,
	touch func(string) (*envVarWrite, error),
	set func(*envVarWrite, *keyRef),
) error {
	for _, value := range values {
		variable, reference, hasReference := strings.Cut(value, "=")
		if !hasReference {
			return failf(codeUsage, "%s %q is not NAME=object:key", flag, value)
		}
		object, key, hasKey := strings.Cut(reference, ":")
		if !hasKey || object == "" || key == "" {
			return failf(codeUsage, "%s %q does not name a key: write NAME=object:key", flag, value)
		}
		target, err := touch(strings.TrimSpace(variable))
		if err != nil {
			return err
		}
		set(target, &keyRef{Name: object, Key: key})
	}
	return nil
}

func removeEnv(parent context.Context, r *Runtime, names []string, environment string, yes bool) error {
	client, err := r.client()
	if err != nil {
		return err
	}
	project, err := r.projectName()
	if err != nil {
		return err
	}
	ctx, cancel := r.context(parent)
	defer cancel()

	found, err := client.project(ctx, project)
	if err != nil {
		return err
	}

	removing := map[string]struct{}{}
	for _, name := range names {
		removing[name] = struct{}{}
	}
	kept := make([]envVarWrite, 0, len(found.Env))
	for _, variable := range found.Env {
		keep := keepEnv(variable)
		if _, drop := removing[variable.Name]; drop {
			if environment == "" {
				delete(removing, variable.Name)
				continue
			}
			entries := keepEnvironments(variable, environment)
			if len(entries) < len(variable.Environments) {
				delete(removing, variable.Name)
			}
			keep.Environments = &entries
		}
		kept = append(kept, keep)
	}
	if len(removing) > 0 {
		missing := make([]string, 0, len(removing))
		for name := range removing {
			missing = append(missing, name)
		}
		slices.Sort(missing)
		if environment != "" {
			return failf(codeNotFound, "%s has no value of its own for %s", environment, strings.Join(missing, ", ")).
				withHint("`kitchen env list` says which environments have one")
		}
		return failf(codeNotFound, "%s has no variable %s", project, strings.Join(missing, ", ")).
			withHint("`kitchen env list` says what there is")
	}

	from := project
	if environment != "" {
		from = environment
	}
	if err := confirm(r, fmt.Sprintf("Remove %s from %s?", strings.Join(names, ", "), from), yes); err != nil {
		return err
	}

	updated, err := client.setEnv(ctx, project, kept)
	if err != nil {
		return err
	}
	return printEnv(r, updated)
}

// mergeEnv is the whole list to send: every variable the project has, by name
// alone unless this command is changing it.
//
// Sending a name with no value is what keeps the value the platform holds —
// which is the only reason a partial change is possible at all against a route
// that replaces the list.
func mergeEnv(existing []envVar, changes map[string]*envVarWrite) []envVarWrite {
	out := make([]envVarWrite, 0, len(existing)+len(changes))
	seen := map[string]struct{}{}

	for _, variable := range existing {
		seen[variable.Name] = struct{}{}
		if changed, ok := changes[variable.Name]; ok {
			out = append(out, *changed)
			continue
		}
		out = append(out, keepEnv(variable))
	}

	added := make([]string, 0, len(changes))
	for name := range changes {
		if _, ok := seen[name]; !ok {
			added = append(added, name)
		}
	}
	slices.Sort(added)
	for _, name := range added {
		out = append(out, *changes[name])
	}
	return out
}

// keepEnv is a variable sent back untouched: name alone keeps the literal value,
// and the reference has to be restated because it is not a value the platform is
// holding on this variable's behalf — it is what the variable *is*. Its
// per-environment entries are kept by not being mentioned.
func keepEnv(variable envVar) envVarWrite {
	return envVarWrite{Name: variable.Name, FromSecret: variable.FromSecret, FromClaim: variable.FromClaim}
}

// readAssignments reads NAME=VALUE lines out of a file, or out of stdin for
// "-". It is deliberately not a shell parser: `export`, quoting rules and
// substitution are how a "simple" .env reader ends up disagreeing with the
// shell about what a value is. Surrounding quotes are stripped because every
// tool that writes these files adds them, and nothing else is interpreted.
func readAssignments(r *Runtime, path string) ([]string, error) {
	var reader *bufio.Scanner
	if path == "-" {
		reader = bufio.NewScanner(r.Stdin)
	} else {
		file, err := os.Open(path)
		if err != nil {
			return nil, fail(codeUsage, "reading "+path+": "+err.Error())
		}
		defer func() { _ = file.Close() }()
		reader = bufio.NewScanner(file)
	}

	assignments := []string{}
	for line := 1; reader.Scan(); line++ {
		text := strings.TrimSpace(reader.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		name, value, ok := strings.Cut(text, "=")
		if !ok {
			return nil, failf(codeUsage, "%s line %d is not NAME=VALUE: %q", path, line, text)
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		assignments = append(assignments, strings.TrimSpace(name)+"="+value)
	}
	if err := reader.Err(); err != nil {
		return nil, fail(codeUsage, "reading "+path+": "+err.Error())
	}
	return assignments, nil
}

// printEnv draws the list after a write. A write answers the project, which is
// the viewer's shape, so there are no literals in it to draw.
func printEnv(r *Runtime, updated *project) error {
	return printEnvList(r, updated.Env, false)
}

func printEnvList(r *Runtime, variables []envVar, values bool) error {
	answer := list[envVar]{Items: variables}
	if answer.Items == nil {
		answer.Items = []envVar{}
	}
	return r.printer().document(answer, func(s tui.Styles) string { return renderEnv(s, answer.Items, values) })
}

// renderEnv draws the list a person reads: what is there, and where each one's
// value comes from — or, where the values were asked for, what each literal
// is. A reference-backed variable draws its reference either way, because that
// is what it holds.
func renderEnv(s tui.Styles, variables []envVar, values bool) string {
	if len(variables) == 0 {
		return "No environment variables.\n"
	}
	rows := make([][]string, 0, len(variables))
	for _, variable := range variables {
		rows = append(rows, []string{
			variable.Name,
			envSource(s, variable, values),
			envPreview(s, variable, values),
		})
		// One environment's own value is a row under its variable: a column
		// per environment would be mostly empty.
		for _, own := range variable.Environments {
			rows = append(rows, []string{
				"  in " + own.Name,
				envSource(s, envVar{
					Set: own.Set, Value: own.Value, FromSecret: own.FromSecret, FromClaim: own.FromClaim,
				}, values),
				"",
			})
		}
	}
	return s.Table([]string{"NAME", "VALUE", "PREVIEW"}, rows)
}

func envSource(s tui.Styles, variable envVar, values bool) string {
	switch {
	case variable.FromSecret != nil:
		return s.Accent.Render("secret " + variable.FromSecret.Name + ":" + variable.FromSecret.Key)
	case variable.FromClaim != nil:
		return s.Accent.Render("claim " + variable.FromClaim.Name + ":" + variable.FromClaim.Key)
	case values && variable.Value != "":
		return variable.Value
	case values:
		return s.Subtle.Render(emptyValue)
	case variable.Set:
		return s.OK.Render("set")
	default:
		return s.Subtle.Render(emptyValue)
	}
}

func envPreview(s tui.Styles, variable envVar, values bool) string {
	switch {
	case values && variable.PreviewValue != "":
		return variable.PreviewValue
	case !values && variable.PreviewSet:
		return s.OK.Render("set")
	default:
		return s.Subtle.Render(noValue)
	}
}
