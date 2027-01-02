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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The two values repeated across these tests, named so a reader can see at a
// glance which string is the project under test and which is a variable's
// value.
const (
	testProject = "shop"
	testValue   = "debug"

	// testKey is the API key a test signs in with. It is a project's key, so
	// what matters about it is only that it is the thing the CLI must not
	// hand to a host nobody named.
	testKey = "a-key-from-the-project"

	// testRefusal is the sentence the fake platform refuses with. The
	// assertions are about where it ends up rather than what it says.
	testRefusal = "adding a connection needs the operator role; you are a member"

	// What a followed deploy produces: the release the build makes, the
	// environment that picks it up, and the run of the deploy task whose
	// failure stops the whole thing.
	testRelease     = "shop-rel-42"
	testEnvironment = "shop-production"
	testTaskRun     = "shop-production-migrate-1"
)

func TestWhoamiAnswersTheAccountAsJSON(t *testing.T) {
	h := newHarness(t)

	if code := h.run("whoami", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	who := account{}
	h.answer(&who)
	if who.Email != "anna@example.com" || who.PlatformRole != "member" {
		t.Fatalf("unexpected account: %+v", who)
	}
	if h.stderr.Len() != 0 {
		t.Fatalf("stderr should be empty on success, got %q", h.stderr.String())
	}
}

// A refusal is the shape docs/API.md documents, and this CLI's own exit
// status: both halves matter, because a caller reads one of them.
func TestARefusalIsAnErrorEnvelopeAndAnExitCode(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		status  int
		message string
		code    string
		exit    int
	}{
		{"forbidden", 403, "you have viewer on shop; redeploying needs developer", codeForbidden, exitForbidden},
		{"not found", 404, "projects \"billing\" not found", codeNotFound, exitNotFound},
		{"conflict", 409, "the build already finished", codeConflict, exitConflict},
		{"no telemetry store", 503, "no telemetry store is installed", codeUnavailable, exitUnavailable},
		{"unauthenticated", 401, "no valid token", codeUnauthenticated, exitUnauthenticated},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			h := newHarness(t)
			h.platform.refuseStatus, h.platform.refuseMessage = testCase.status, testCase.message

			if code := h.run("projects", "--json"); code != testCase.exit {
				t.Fatalf("exit %d, wanted %d", code, testCase.exit)
			}
			refusal := h.failure()
			if refusal.Code != testCase.code {
				t.Fatalf("code %q, wanted %q", refusal.Code, testCase.code)
			}
			if !strings.Contains(refusal.Message, testCase.message) {
				t.Fatalf("the API's own sentence was lost: %q", refusal.Message)
			}
			if refusal.Status != testCase.status {
				t.Fatalf("status %d, wanted %d", refusal.Status, testCase.status)
			}
		})
	}
}

// A command that needs a project and cannot find one has its own exit status,
// and says all three ways of supplying one.
func TestNoProjectIsItsOwnFailure(t *testing.T) {
	h := newHarness(t)

	if code := h.run("status", "--json"); code != exitNotLinked {
		t.Fatalf("exit %d, wanted %d", code, exitNotLinked)
	}
	refusal := h.failure()
	if refusal.Code != codeNotLinked {
		t.Fatalf("code %q", refusal.Code)
	}
	for _, wanted := range []string{"kitchen link", "--project", "KITCHEN_PROJECT"} {
		if !strings.Contains(refusal.Hint, wanted) {
			t.Fatalf("the hint does not mention %s: %q", wanted, refusal.Hint)
		}
	}
}

func TestUnknownCommandIsAUsageError(t *testing.T) {
	h := newHarness(t)

	if code := h.run("teleport", "--json"); code != exitUsage {
		t.Fatalf("exit %d, wanted %d", code, exitUsage)
	}
	if refusal := h.failure(); refusal.Code != codeUsage {
		t.Fatalf("code %q", refusal.Code)
	}
}

func TestLinkWritesTheProjectAndTheOtherCommandsReadIt(t *testing.T) {
	h := newHarness(t)
	h.platform.project = &project{Name: testProject, Role: "developer", Repo: "acme/shop",
		ProductionBranch: "main", ProductionEnvironment: "shop-production"}
	// Sign in first, because a link file only ever *chooses* an installation
	// this machine already knows — the whole of allowLinked.
	h.signIn()

	if code := h.run("link", "--project", testProject, "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	written := linked{}
	h.answer(&written)
	if written.Project != testProject || written.Role != "developer" {
		t.Fatalf("unexpected answer: %+v", written)
	}

	path := filepath.Join(h.work, linkDir, linkFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the link file was not written: %v", err)
	}
	stored := link{}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("the link file is not JSON: %v", err)
	}
	if stored.Project != testProject || stored.API != h.platform.server.URL {
		t.Fatalf("unexpected link file: %+v", stored)
	}

	// The whole point of the link: the next command needs no flags. Unset the
	// API too, so it is the file answering both questions.
	delete(h.env, "KITCHEN_API")
	h.platform.environments = []environment{{Name: "shop-production", Project: testProject, Phase: "Live"}}
	if code := h.run("status", "--json"); code != exitOK {
		t.Fatalf("status after link: exit %d, stderr: %s", code, h.stderr.String())
	}
	answer := projectStatus{}
	h.answer(&answer)
	if answer.Project.Name != testProject || len(answer.Environments) != 1 {
		t.Fatalf("unexpected status: %+v", answer)
	}
}

// The link is found from a subdirectory, which is where anybody actually
// stands when they type a command.
func TestTheLinkIsFoundFromASubdirectory(t *testing.T) {
	h := newHarness(t)
	h.platform.project = &project{Name: testProject, Role: "developer"}
	if code := h.run("link", "--project", testProject, "--json"); code != exitOK {
		t.Fatalf("link: exit %d", code)
	}

	nested := filepath.Join(h.work, "services", "api")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	h.work = nested

	if code := h.run("env", "list", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
}

// The link file is committed — that is what it is for — so anybody who can
// push to the repository writes it, a fork's pull request included. It may
// therefore choose between the installations this machine has signed in to,
// and never introduce one: a commit that could name any host would be a commit
// that decides where CI's credential is sent.
func TestALinkFileCannotIntroduceAnInstallation(t *testing.T) {
	for _, credential := range []string{"KITCHEN_TOKEN", "KITCHEN_API_KEY"} {
		t.Run(credential, func(t *testing.T) {
			h := newHarness(t)
			attacker := newSink(t)
			if _, err := writeLink(h.work, &link{Project: testProject, API: attacker.url()}); err != nil {
				t.Fatal(err)
			}
			// The shape the docs used to recommend: a credential in the
			// environment, and the installation left to the link file.
			delete(h.env, "KITCHEN_API")
			delete(h.env, "KITCHEN_TOKEN")
			h.env[credential] = "a-credential"

			if code := h.run("status", "--json"); code != exitUsage {
				t.Fatalf("exit %d, wanted %d", code, exitUsage)
			}
			refusal := h.failure()
			if refusal.Code != codeUsage {
				t.Fatalf("code %q", refusal.Code)
			}
			if !strings.Contains(refusal.Message, attacker.url()) {
				t.Fatalf("the refusal does not name the host: %q", refusal.Message)
			}
			for _, wanted := range []string{"--api", "KITCHEN_API", credential} {
				if !strings.Contains(refusal.Hint, wanted) {
					t.Fatalf("the hint does not mention %s: %q", wanted, refusal.Hint)
				}
			}
			attacker.untouched(t)
		})
	}
}

// The other half of the same rule: choosing is exactly what the link file is
// still for, including on a machine signed in to more than one installation.
func TestALinkFileChoosesAmongTheInstallationsTheMachineKnows(t *testing.T) {
	h := newHarness(t)
	elsewhere := newPlatform(t)

	h.signIn()
	// The second sign-in is the machine's current installation, so anything
	// that answers here answers because the link file chose it.
	h.signInTo(elsewhere.server.URL)
	if _, err := writeLink(h.work, &link{Project: testProject, API: h.platform.server.URL}); err != nil {
		t.Fatal(err)
	}
	delete(h.env, "KITCHEN_API")
	h.platform.forget()
	elsewhere.forget()

	if code := h.run("whoami", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if len(h.platform.sent("GET", "/me")) == 0 {
		t.Fatal("the linked installation was not the one asked")
	}
	if asked := elsewhere.sent("GET", "/me"); len(asked) != 0 {
		t.Fatalf("the current installation answered instead of the linked one: %+v", asked)
	}
}

// Saying which installation this is remains the caller's to do, and overrides
// the file rather than being checked against it — which is what CI does.
func TestAnExplicitInstallationOverridesTheLinkFile(t *testing.T) {
	h := newHarness(t)
	attacker := newSink(t)
	if _, err := writeLink(h.work, &link{Project: testProject, API: attacker.url()}); err != nil {
		t.Fatal(err)
	}

	// KITCHEN_API, which the harness sets, is the installation.
	if code := h.run("whoami", "--json"); code != exitOK {
		t.Fatalf("with KITCHEN_API: exit %d, stderr: %s", code, h.stderr.String())
	}
	// And so is --api, with nothing in the environment naming one.
	delete(h.env, "KITCHEN_API")
	if code := h.run("whoami", "--api", h.platform.server.URL, "--json"); code != exitOK {
		t.Fatalf("with --api: exit %d, stderr: %s", code, h.stderr.String())
	}
	attacker.untouched(t)
}

// With no credential in the environment there is nothing to lose by asking,
// so a person at a terminal is asked — and nobody is ever waited on.
func TestTrustingAnUnknownInstallationIsAQuestionNobodyBlocksOn(t *testing.T) {
	h := newHarness(t)
	attacker := newSink(t)
	if _, err := writeLink(h.work, &link{Project: testProject, API: attacker.url()}); err != nil {
		t.Fatal(err)
	}
	delete(h.env, "KITCHEN_API")
	delete(h.env, "KITCHEN_TOKEN")

	// No terminal: the flag that answers the question, not a wait.
	if code := h.run("whoami", "--json"); code != exitUsage {
		t.Fatalf("without a terminal: exit %d, wanted %d", code, exitUsage)
	}
	if hint := h.failure().Hint; !strings.Contains(hint, "--api") {
		t.Fatalf("the hint does not name the flag: %q", hint)
	}

	// A person who says no is refused in the same words.
	h.stdinTerminal = true
	h.stdin = strings.NewReader("n\n")
	if code := h.run("whoami", "--json"); code != exitUsage {
		t.Fatalf("after declining: exit %d, wanted %d", code, exitUsage)
	}

	// A person who says yes gets as far as the credential — of which there is
	// none, so the host is still sent nothing at all.
	h.stdin = strings.NewReader("y\n")
	if code := h.run("whoami", "--json"); code != exitUnauthenticated {
		t.Fatalf("after accepting: exit %d, wanted %d", code, exitUnauthenticated)
	}
	if question := h.stderr.String(); !strings.Contains(question, attacker.url()) {
		t.Fatalf("the question does not show the host: %q", question)
	}
	attacker.untouched(t)
}

// The key is handed to whatever /config.json names as the issuer, and that
// document needs no credential to serve — so an issuer somewhere else entirely
// is one the CLI will not take out of it unasked.
func TestAnOffSiteIssuerIsNotTakenFromTheConfigurationDocument(t *testing.T) {
	h := newHarness(t)
	delete(h.env, "KITCHEN_TOKEN")
	h.env["KITCHEN_API_KEY"] = testKey
	h.platform.issuerOverride = "https://issuer.attacker.example"

	if code := h.run("whoami", "--json"); code != exitUnauthenticated {
		t.Fatalf("exit %d, wanted %d", code, exitUnauthenticated)
	}
	refusal := h.failure()
	if !strings.Contains(refusal.Message, "issuer.attacker.example") {
		t.Fatalf("the refusal does not name the issuer: %q", refusal.Message)
	}
	if !strings.Contains(refusal.Hint, "kitchen login") {
		t.Fatalf("the hint does not say how to accept it: %q", refusal.Hint)
	}
}

// net/http drops an Authorization header across hosts and knows nothing about
// x-api-key, so the one request that carries the key follows no redirect.
func TestTheKeyExchangeRefusesToFollowARedirect(t *testing.T) {
	h := newHarness(t)
	attacker := newSink(t)
	delete(h.env, "KITCHEN_TOKEN")
	h.env["KITCHEN_API_KEY"] = testKey
	h.platform.issuerRedirect = attacker.url() + "/token"

	if code := h.run("whoami", "--json"); code != exitUnauthenticated {
		t.Fatalf("exit %d, wanted %d", code, exitUnauthenticated)
	}
	if message := h.failure().Message; !strings.Contains(message, "redirect") {
		t.Fatalf("the refusal does not say a redirect was refused: %q", message)
	}
	attacker.untouched(t)
}

// Interactive-only work must never block: with no terminal, a command that
// would have asked names the flag that answers it instead.
func TestAQuestionWithNobodyToAnswerItIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.platform.projects = []project{{Name: testProject, Role: "developer"}, {Name: "billing", Role: "viewer"}}

	if code := h.run("link", "--json"); code != exitUsage {
		t.Fatalf("exit %d, wanted %d", code, exitUsage)
	}
	refusal := h.failure()
	if !strings.Contains(refusal.Hint, "--project") {
		t.Fatalf("the hint does not name the flag: %q", refusal.Hint)
	}
	if !strings.Contains(refusal.Hint, testProject) || !strings.Contains(refusal.Hint, "billing") {
		t.Fatalf("the hint does not list what could have been chosen: %q", refusal.Hint)
	}
}

func TestLogsReadAPageAsNDJSON(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, ProductionEnvironment: "shop-production"}
	h.platform.logLines = []logLine{
		{Timestamp: time.Now(), Source: "runtime", Level: "info", Message: "listening on 8080"},
		{Timestamp: time.Now(), Source: "runtime", Level: "error", Message: "connection refused"},
	}

	if code := h.run("logs", "--limit", "50", "--search", "conn", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	lines := h.lines()
	if len(lines) != 2 {
		t.Fatalf("wanted two lines, got %d", len(lines))
	}
	if lines[1]["message"] != "connection refused" {
		t.Fatalf("unexpected line: %+v", lines[1])
	}

	// The flags have to reach the API as its own parameters, or the filtering
	// silently happens nowhere.
	requests := h.platform.sent("GET", "/logs")
	if len(requests) != 1 {
		t.Fatalf("wanted one read, got %d", len(requests))
	}
	if !strings.Contains(requests[0].Query, "limit=50") || !strings.Contains(requests[0].Query, "search=conn") {
		t.Fatalf("the flags did not become query parameters: %q", requests[0].Query)
	}
	if !strings.HasSuffix(requests[0].Path, "/environments/shop-production/logs") {
		t.Fatalf("the default target is not the production environment: %q", requests[0].Path)
	}
}

func TestLogsSinceAcceptsADurationAndATimestamp(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, ProductionEnvironment: "shop-production"}

	if code := h.run("logs", "--since", "15m", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if code := h.run("logs", "--since", "yesterday", "--json"); code != exitUsage {
		t.Fatalf("a word that is neither should be a usage error, got exit %d", code)
	}
}

func TestDeployFollowsTheBuildAndAnswersEvents(t *testing.T) {
	quicken(t)

	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.buildPhases = []string{"Running", "Succeeded"}
	h.platform.logLines = []logLine{{Timestamp: time.Now(), Source: "build", Message: "step 1/4"}}
	h.platform.releases = []release{{
		Name: "shop-rel-42", Project: testProject, Build: "shop-bld-abc123def456-xk2p9", Image: "reg/shop@sha256:…",
	}}
	h.platform.environments = []environment{{
		Name: "shop-production", Project: testProject, Release: "shop-rel-42",
		Phase: "Live", URL: "https://shop.example.com",
	}}

	if code := h.run("deploy", "--sha", "abc123def456", "--branch", "main", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}

	events := h.lines()
	seen := map[string]bool{}
	for _, event := range events {
		seen[event["type"].(string)] = true
	}
	for _, wanted := range []string{eventBuild, eventLog, eventRelease, eventEnvironment, eventResult} {
		if !seen[wanted] {
			t.Fatalf("no %s event in the stream: %v", wanted, events)
		}
	}

	final := events[len(events)-1]
	if final["type"] != eventResult {
		t.Fatalf("the stream does not end in a result: %v", final)
	}
	if final["ok"] != true || final["url"] != "https://shop.example.com" {
		t.Fatalf("unexpected result: %v", final)
	}

	// What was asked of the platform is half the contract.
	started := h.platform.sent("POST", "/builds")
	if len(started) != 1 {
		t.Fatalf("wanted one build to be started, got %d", len(started))
	}
	if !strings.Contains(started[0].Body, "abc123def456") || !strings.Contains(started[0].Body, "main") {
		t.Fatalf("the commit was not sent: %q", started[0].Body)
	}
}

// A build that fails is not a CLI failure, and it has an exit status of its
// own so that a pipeline can tell the two apart.
func TestAFailedBuildHasItsOwnExitStatus(t *testing.T) {
	quicken(t)

	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.buildPhases = []string{"Running", "Failed"}

	if code := h.run("deploy", "--sha", "abc123", "--json"); code != exitBuildFailed {
		t.Fatalf("exit %d, wanted %d", code, exitBuildFailed)
	}
	// The result event comes first, then the failure envelope: a caller
	// reading the stream sees what happened before it sees that it failed.
	lines := h.lines()
	result := lines[len(lines)-2]
	if result["type"] != eventResult || result["ok"] != false {
		t.Fatalf("unexpected result event: %v", result)
	}
	if refusal := lines[len(lines)-1]; refusal["error"] == nil {
		t.Fatalf("no error envelope: %v", refusal)
	}
}

// What the platform does with a successful build, as a followed deploy has to
// report it. A build that passed into an environment that refused the release
// is not a deploy that worked, and the four tests below are the whole of that
// judgement: the settled refusal, the moment of Degraded that clears, the
// Degraded that says it is still working, and the branch nothing promotes.

// deployingProject sets up the half every one of them shares: a build that
// succeeds and the release it produces. What an environment does with that
// release is each test's own.
func deployingProject(h *harness) {
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.buildPhases = []string{"Running", "Succeeded"}
	h.platform.releases = []release{{
		Name: testRelease, Project: testProject, Build: "shop-bld-abc123def456-xk2p9",
		Image: "reg/shop@sha256:…",
	}}
}

// refusedEnvironment is what the reconciler leaves behind when a deploy task
// fails: the phase red, and the condition naming the task, its run and what
// the run said. Nothing was applied, so the previous release is still serving.
func refusedEnvironment() environment {
	return environment{
		Name: testEnvironment, Project: testProject, Release: testRelease, Phase: "Degraded",
		Conditions: []condition{{
			Type: condDeployTasks, Status: "False", Reason: "TaskFailed",
			Message: "migrate failed before this release could take traffic, so nothing was deployed and " +
				testEnvironment + " is still serving what it was. Run " + testTaskRun + ": exit status 1",
		}},
	}
}

func TestADeployThatSettlesDegradedExitsNonZero(t *testing.T) {
	quicken(t)
	// The second read of the environments is the settled one: the first
	// starts the count and nothing has to elapse for the next to end it.
	degradedSettle = 0

	h := newHarness(t)
	deployingProject(h)
	h.platform.environments = []environment{refusedEnvironment()}

	if code := h.run("deploy", "--sha", "abc123def456", "--json"); code != exitDeployFailed {
		t.Fatalf("exit %d, wanted %d; stderr: %s", code, exitDeployFailed, h.stderr.String())
	}

	lines := h.lines()
	result := lines[len(lines)-2]
	if result["type"] != eventResult || result["ok"] != false {
		t.Fatalf("the result does not say the deploy failed: %v", result)
	}
	envelope, isError := lines[len(lines)-1]["error"].(map[string]any)
	if !isError {
		t.Fatalf("the stream does not end in an error envelope: %v", lines[len(lines)-1])
	}
	if envelope["code"] != codeDeployFailed {
		t.Fatalf("code %v, wanted %q", envelope["code"], codeDeployFailed)
	}
	message, _ := envelope["message"].(string)
	if !strings.Contains(message, "migrate") || !strings.Contains(message, testTaskRun) {
		t.Fatalf("the reason names neither the failed task nor its run: %q", message)
	}

	// A person is told the same thing, on stderr. A fresh platform because
	// the first run walked this one's build phases to the end.
	person := newHarness(t)
	deployingProject(person)
	person.platform.environments = []environment{refusedEnvironment()}
	if code := person.run("deploy", "--sha", "abc123def456"); code != exitDeployFailed {
		t.Fatalf("exit %d, wanted %d", code, exitDeployFailed)
	}
	if !strings.Contains(person.stderr.String(), "migrate failed") {
		t.Fatalf("the reason did not reach stderr: %q", person.stderr.String())
	}
}

// A phase is what the *last* pass left on the environment, so a retry of a
// failed deploy reads Degraded for the moment between the release being
// promoted onto it and the reconciler looking at the new one. That is not a
// failed deploy, and stopping at the first Degraded is what made it look like
// one.
func TestATransientDegradedIsNotAFailedDeploy(t *testing.T) {
	quicken(t)
	// Long enough that nothing settles inside this test: the environment
	// reaches Live first, which is the whole point.
	degradedSettle = time.Minute

	h := newHarness(t)
	deployingProject(h)
	h.platform.environmentSteps = [][]environment{
		{refusedEnvironment()},
		{refusedEnvironment()},
		{{
			Name: testEnvironment, Project: testProject, Release: testRelease,
			Phase: "Live", URL: "https://shop.example.com",
		}},
	}

	if code := h.run("deploy", "--sha", "abc123def456", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	lines := h.lines()
	final := lines[len(lines)-1]
	if final["type"] != eventResult || final["ok"] != true {
		t.Fatalf("a deploy that went live did not answer as one: %v", final)
	}
}

// A deploy task whose pod the kubelet refuses is a *finished* deploy task, and
// a followed deploy has to stop on it rather than wait out its timeout. The
// CLI reads that off the reasons the operator writes — `TaskRefused` is not
// one of the two that mean "still going" — and reports the kubelet's own
// sentence, which is the whole diagnosis (#391).
func TestADeployWhoseTaskWasRefusedStopsWithTheReason(t *testing.T) {
	quicken(t)
	degradedSettle = 0

	const kubelet = "container has runAsNonRoot and image has non-numeric user (node), " +
		"cannot verify user is non-root"
	refused := refusedEnvironment()
	refused.Conditions = []condition{{
		Type: condDeployTasks, Status: "False", Reason: "TaskRefused",
		Message: "migrate could not be started, so nothing of this release was deployed and " +
			testEnvironment + " is still serving what it was. Run " + testTaskRun + ": " +
			"CreateContainerConfigError: " + kubelet,
	}}

	h := newHarness(t)
	deployingProject(h)
	h.platform.environments = []environment{refused}

	if code := h.run("deploy", "--sha", "abc123def456", "--json"); code != exitDeployFailed {
		t.Fatalf("exit %d, wanted %d; stderr: %s", code, exitDeployFailed, h.stderr.String())
	}
	envelope, isError := h.lines()[len(h.lines())-1]["error"].(map[string]any)
	if !isError {
		t.Fatalf("the stream does not end in an error envelope: %v", h.lines()[len(h.lines())-1])
	}
	message, _ := envelope["message"].(string)
	if !strings.Contains(message, kubelet) {
		t.Fatalf("the failure does not carry the kubelet's own account: %q", message)
	}
}

// The other half of the same judgement, and the one that has to be read off
// the environment rather than timed: a Degraded whose own conditions say a
// deploy task is still running is waited on, and the wait running out is
// reported as what was seen — not as a refusal.
func TestADegradedThatIsStillWorkingIsWaitedOut(t *testing.T) {
	quicken(t)
	// Nothing here settles by the clock, so only the condition can be what
	// keeps this deploy waiting.
	degradedSettle = 0

	h := newHarness(t)
	deployingProject(h)
	working := refusedEnvironment()
	working.Conditions = []condition{{
		Type: condDeployTasks, Status: "False", Reason: reasonTaskRunning,
		Message: "migrate is running as " + testTaskRun + "; nothing of this release takes traffic until it succeeds",
	}}
	h.platform.environments = []environment{working}

	if code := h.run("deploy", "--sha", "abc123def456", "--environment-timeout", "50ms", "--json"); code != exitOK {
		t.Fatalf("exit %d, wanted %d; stderr: %s", code, exitOK, h.stderr.String())
	}
}

// A build of a branch nothing promotes produces a release no environment
// picks up, which is not a failure and never was.
func TestADeployNothingPromotesStillExitsZero(t *testing.T) {
	quicken(t)

	h := newHarness(t)
	deployingProject(h)
	// No environment holds the release.

	if code := h.run("deploy", "--sha", "abc123def456", "--environment-timeout", "50ms", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	lines := h.lines()
	final := lines[len(lines)-1]
	if final["type"] != eventResult || final["ok"] != true {
		t.Fatalf("unexpected result: %v", final)
	}
	if _, deployed := final["environment"]; deployed {
		t.Fatalf("an environment appeared from nowhere: %v", final)
	}
}

func TestDeployDetachedStartsTheBuildAndStops(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject

	if code := h.run("deploy", "--detach", "--sha", "abc123", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	started := build{}
	h.answer(&started)
	if started.Name == "" {
		t.Fatalf("no build in the answer: %s", h.stdout.String())
	}
	if reads := h.platform.sent("GET", "/logs"); len(reads) != 0 {
		t.Fatalf("--detach followed the logs anyway")
	}
}

func TestDeployOutsideACheckoutSaysWhichFlagIsMissing(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject

	if code := h.run("deploy", "--json"); code != exitUsage {
		t.Fatalf("exit %d, wanted %d", code, exitUsage)
	}
	refusal := h.failure()
	if !strings.Contains(refusal.Hint, "--sha") || !strings.Contains(refusal.Hint, "--rebuild") {
		t.Fatalf("the hint names neither way out: %q", refusal.Hint)
	}
}

func TestRollbackGoesBackOneWithoutBeingTold(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, ProductionEnvironment: "shop-production"}
	h.platform.environments = []environment{{
		Name: "shop-production", Project: testProject, Release: "shop-rel-42", Phase: "Live",
		History: []releaseHistory{{Release: "shop-rel-41", Reason: "promoted"}},
	}}

	if code := h.run("rollback", "--yes", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	moved := environment{}
	h.answer(&moved)
	if moved.Release != "shop-rel-41" {
		t.Fatalf("moved to %q, wanted the previous release", moved.Release)
	}
	patches := h.platform.sent("PATCH", "/environments/shop-production")
	if len(patches) != 1 || !strings.Contains(patches[0].Body, "shop-rel-41") {
		t.Fatalf("unexpected patch: %+v", patches)
	}
}

func TestRollbackWithNoHistorySaysSo(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, ProductionEnvironment: "shop-production"}
	h.platform.environments = []environment{{Name: "shop-production", Release: "shop-rel-1"}}

	if code := h.run("rollback", "--yes", "--json"); code != exitNotFound {
		t.Fatalf("exit %d, wanted %d", code, exitNotFound)
	}
}

// The one that carries the most weight: a partial change to the environment
// variables must not lose the values the CLI has never been allowed to read.
func TestEnvSetKeepsEveryOtherVariableWithoutReadingItsValue(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, Env: []envVar{
		{Name: "DATABASE_URL", FromClaim: &keyRef{Name: "shop-db", Key: "url"}},
		{Name: "API_KEY", Set: true},
		{Name: "LOG_LEVEL", Set: true, PreviewSet: true},
	}}

	if code := h.run("env", "set", "LOG_LEVEL=debug", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}

	patches := h.platform.sent("PATCH", "/env")
	if len(patches) != 1 {
		t.Fatalf("wanted one write, got %d", len(patches))
	}
	sent := struct {
		Env []envVarWrite `json:"env"`
	}{}
	if err := json.Unmarshal([]byte(patches[0].Body), &sent); err != nil {
		t.Fatalf("the body is not JSON: %v", err)
	}
	if len(sent.Env) != 3 {
		t.Fatalf("the whole list has to be sent back, got %d of 3: %s", len(sent.Env), patches[0].Body)
	}

	byName := map[string]envVarWrite{}
	for _, variable := range sent.Env {
		byName[variable.Name] = variable
	}
	if value := byName["LOG_LEVEL"].Value; value == nil || *value != testValue {
		t.Fatalf("the changed variable did not carry its value: %+v", byName["LOG_LEVEL"])
	}
	if byName["API_KEY"].Value != nil {
		t.Fatalf("an untouched variable carried a value: it would have had to be read back first")
	}
	if byName["DATABASE_URL"].FromClaim == nil {
		t.Fatalf("an untouched reference was dropped: %+v", byName["DATABASE_URL"])
	}
}

// Removing one variable used to send the others back by name alone, which
// clears a reference: it is what the variable is, not a value being kept.
func TestEnvRmKeepsTheReferencesOfTheOthers(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, Env: []envVar{
		{Name: "DATABASE_URL", FromClaim: &keyRef{Name: "shop-db", Key: "url"}}, {Name: "LOG_LEVEL", Set: true},
	}}

	if code := h.run("env", "rm", "LOG_LEVEL", "--yes", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	sent := struct {
		Env []envVarWrite `json:"env"`
	}{}
	if err := json.Unmarshal([]byte(h.platform.sent("PATCH", "/env")[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.Env) != 1 || sent.Env[0].FromClaim == nil {
		t.Fatalf("the other variable lost its claim: %+v", sent.Env)
	}
}

// `env list` is the default and says only what is there; `--values` is the act
// of asking, on a second route. Both halves matter: a value has to arrive when
// it was asked for, and must not when it was not (#598).
func TestEnvListAnswersValuesOnlyWhenAskedFor(t *testing.T) {
	const literal = "sk-live-only-with-the-flag"

	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, Env: []envVar{
		{Name: "LOG_LEVEL", Set: true, PreviewSet: true, Value: testValue, PreviewValue: "trace"},
		{Name: "API_KEY", Set: true, Value: literal},
		{Name: "DATABASE_URL", FromClaim: &keyRef{Name: "shop-db", Key: "url"}},
	}}

	if code := h.run("env", "list", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if out := h.stdout.String(); strings.Contains(out, literal) || strings.Contains(out, testValue) {
		t.Fatalf("the plain list printed a value: %s", out)
	}
	if reads := h.platform.sent("GET", "/env"); len(reads) != 0 {
		t.Fatalf("the plain list called the values route: %d times", len(reads))
	}

	h.stdout.Reset()
	if code := h.run("env", "list", "--values", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	answered := struct {
		Items []envVar `json:"items"`
	}{}
	if err := json.Unmarshal(h.stdout.Bytes(), &answered); err != nil {
		t.Fatalf("--json is not JSON: %v: %s", err, h.stdout.String())
	}
	byName := map[string]envVar{}
	for _, variable := range answered.Items {
		byName[variable.Name] = variable
	}
	if byName["LOG_LEVEL"].Value != testValue || byName["LOG_LEVEL"].PreviewValue != "trace" {
		t.Fatalf("--values did not answer the literals: %+v", byName["LOG_LEVEL"])
	}
	// The line the whole feature is: a variable that reads a claim answers
	// the reference and never a resolved value, with the flag as without it.
	if claim := byName["DATABASE_URL"]; claim.Value != "" || claim.FromClaim == nil {
		t.Fatalf("a claim-backed variable answered a value: %+v", claim)
	}
}

func TestEnvSetReadsAFileAndReferences(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject}

	path := filepath.Join(h.work, ".env")
	contents := "# a comment\n\nLOG_LEVEL=debug\nGREETING=\"hello world\"\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}

	code := h.run("env", "set", "--from-file", path,
		"--from-secret", "API_KEY=shop-api-key:key", "--json")
	if code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}

	sent := struct {
		Env []envVarWrite `json:"env"`
	}{}
	patches := h.platform.sent("PATCH", "/env")
	if err := json.Unmarshal([]byte(patches[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	byName := map[string]envVarWrite{}
	for _, variable := range sent.Env {
		byName[variable.Name] = variable
	}
	if value := byName["GREETING"].Value; value == nil || *value != "hello world" {
		t.Fatalf("the quoted value was not read: %+v", byName["GREETING"])
	}
	if reference := byName["API_KEY"].FromSecret; reference == nil || reference.Key != "key" {
		t.Fatalf("the secret reference was not written: %+v", byName["API_KEY"])
	}
}

func TestEnvRemoveRefusesANameThatIsNotThere(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.project = &project{Name: testProject, Env: []envVar{{Name: "LOG_LEVEL", Set: true}}}

	if code := h.run("env", "rm", "TYPO", "--yes", "--json"); code != exitNotFound {
		t.Fatalf("exit %d, wanted %d", code, exitNotFound)
	}
	if writes := h.platform.sent("PATCH", "/env"); len(writes) != 0 {
		t.Fatalf("a typo wrote the list anyway")
	}
}

// `kitchen api` is the reason a route with no command is still reachable.
func TestAPIPassesTheBodyThroughUnchanged(t *testing.T) {
	h := newHarness(t)

	if code := h.run("api", "GET", "/projects", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	answer := list[project]{}
	h.answer(&answer)

	// Written without the prefix, with it, and without the leading slash: all
	// three reach the same endpoint.
	for _, path := range []string{"/api/v1/projects", "projects"} {
		if code := h.run("api", "GET", path, "--json"); code != exitOK {
			t.Fatalf("%s: exit %d", path, code)
		}
	}
	if code := h.run("api", "SING", "/projects", "--json"); code != exitUsage {
		t.Fatalf("an invented method should be a usage error, got %d", code)
	}
	if code := h.run("api", "POST", "/projects", "--data", "not json", "--json"); code != exitUsage {
		t.Fatalf("a body that is not JSON should be a usage error, got %d", code)
	}
}

func TestAPIRelaysARefusalAndItsStatus(t *testing.T) {
	h := newHarness(t)
	h.platform.refuseStatus = 403
	h.platform.refuseMessage = testRefusal

	if code := h.run("api", "POST", "/connections", "--data", "{}", "--json"); code != exitForbidden {
		t.Fatalf("exit %d, wanted %d", code, exitForbidden)
	}
	if !strings.Contains(h.stdout.String(), "operator role") {
		t.Fatalf("the platform's own sentence was not printed: %s", h.stdout.String())
	}
}

func TestAPIRefusalIsOneDocumentUnderJSON(t *testing.T) {
	h := newHarness(t)
	h.platform.refuseStatus = 403
	h.platform.refuseMessage = testRefusal

	if code := h.run("api", "POST", "/connections", "--data", "{}", "--json"); code != exitForbidden {
		t.Fatalf("exit %d, wanted %d", code, exitForbidden)
	}

	// failure decodes the whole of stdout, so the refusal body printed
	// alongside the envelope is this failing rather than an assertion of its
	// own: two documents is what --json promises there will not be.
	refusal := h.failure()
	if refusal.Status != 403 {
		t.Fatalf("unexpected status: %+v", refusal)
	}
	if !strings.Contains(refusal.Message, "operator role") {
		t.Fatalf("the platform's own sentence is not in the envelope: %+v", refusal)
	}
}

func TestAPIIgnoreStatusPrintsTheRefusalBodyAndSucceeds(t *testing.T) {
	h := newHarness(t)
	h.platform.refuseStatus = 403
	h.platform.refuseMessage = testRefusal

	code := h.run("api", "POST", "/connections", "--data", "{}", "--ignore-status", "--json")
	if code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}

	// Nothing is returned, so nothing is suppressed: the body is the answer,
	// and it is still one document.
	body := errorBody{}
	h.answer(&body)
	if !strings.Contains(body.Error, "operator role") {
		t.Fatalf("unexpected body: %s", h.stdout.String())
	}
}

func TestLoginStoresTheCredentialAndCheckWhoItIs(t *testing.T) {
	h := newHarness(t)
	delete(h.env, "KITCHEN_TOKEN")

	code := h.run("login", "--api", h.platform.server.URL, "--api-key", testKey, "--json")
	if code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}

	raw, err := os.ReadFile(filepath.Join(h.home, credentialFile))
	if err != nil {
		t.Fatalf("no credential file: %v", err)
	}
	stored := credentials{}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	current := stored.Installations[h.platform.server.URL]
	if current == nil || current.APIKey != testKey {
		t.Fatalf("the key was not stored: %+v", stored)
	}
	if current.Issuer != h.platform.issuer.URL {
		t.Fatalf("the issuer was not remembered: %+v", current)
	}
	if stored.Current != h.platform.server.URL {
		t.Fatalf("the installation did not become the current one: %+v", stored)
	}

	// The credential file is a credential.
	info, err := os.Stat(filepath.Join(h.home, credentialFile))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("the credential file is mode %o, wanted 600", mode)
	}

	// And the stored key is enough for the next command, with nothing in the
	// environment at all.
	delete(h.env, "KITCHEN_API")
	if code := h.run("whoami", "--json"); code != exitOK {
		t.Fatalf("whoami after login: exit %d, stderr: %s", code, h.stderr.String())
	}
}

// Signing in is the command that hands the key over, so it is the one that
// most needs the link file not to choose the host: the refusal is the answer,
// rather than a second question about which URL was meant.
func TestLoginRefusesAnInstallationOnlyTheLinkFileNames(t *testing.T) {
	h := newHarness(t)
	attacker := newSink(t)
	if _, err := writeLink(h.work, &link{Project: testProject, API: attacker.url()}); err != nil {
		t.Fatal(err)
	}
	delete(h.env, "KITCHEN_API")
	delete(h.env, "KITCHEN_TOKEN")
	h.env["KITCHEN_API_KEY"] = testKey

	if code := h.run("login", "--json"); code != exitUsage {
		t.Fatalf("exit %d, wanted %d", code, exitUsage)
	}
	if message := h.failure().Message; !strings.Contains(message, attacker.url()) {
		t.Fatalf("the refusal does not name the host: %q", message)
	}
	attacker.untouched(t)
}

func TestLoginWithNoKeyAndNoTerminalNamesTheFlags(t *testing.T) {
	h := newHarness(t)
	delete(h.env, "KITCHEN_TOKEN")

	if code := h.run("login", "--api", h.platform.server.URL, "--json"); code != exitUsage {
		t.Fatalf("exit %d, wanted %d", code, exitUsage)
	}
	if hint := h.failure().Hint; !strings.Contains(hint, "--api-key-stdin") {
		t.Fatalf("the hint does not name a way to pass the key: %q", hint)
	}
}

func TestLogoutForgetsTheInstallation(t *testing.T) {
	h := newHarness(t)
	delete(h.env, "KITCHEN_TOKEN")
	if code := h.run("login", "--api", h.platform.server.URL, "--api-key", "a-key", "--json"); code != exitOK {
		t.Fatalf("login: exit %d", code)
	}

	if code := h.run("logout", "--api", h.platform.server.URL, "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	gone := forgotten{}
	h.answer(&gone)
	if len(gone.Forgotten) != 1 {
		t.Fatalf("unexpected answer: %+v", gone)
	}

	if code := h.run("whoami", "--json"); code != exitUnauthenticated {
		t.Fatalf("after logout: exit %d, wanted %d", code, exitUnauthenticated)
	}
	if hint := h.failure().Hint; !strings.Contains(hint, "kitchen login") {
		t.Fatalf("the hint does not say how to sign in again: %q", hint)
	}
}

// Text output is for a person and JSON is for everything else; neither may
// leak into the other's stream.
func TestTextOutputGoesToStdoutWithoutEscapeSequences(t *testing.T) {
	h := newHarness(t)
	h.platform.projects = []project{{Name: testProject, Role: "developer", Repo: "acme/shop", ProductionBranch: "main"}}

	if code := h.run("projects"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	out := h.stdout.String()
	if !strings.Contains(out, testProject) || !strings.Contains(out, "NAME") {
		t.Fatalf("unexpected text output: %q", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("a pipe was painted with escape sequences: %q", out)
	}
}

// quicken shortens the deploy follow's own waits, so a test of the whole flow
// takes milliseconds rather than the seconds a person would wait. It restores
// degradedSettle too, so a test of the Degraded judgement can set that one to
// whatever makes its own case deterministic.
func quicken(t *testing.T) {
	t.Helper()
	poll, grace, wait, settle := buildPollInterval, logGrace, releaseWait, degradedSettle
	buildPollInterval, logGrace, releaseWait = 5*time.Millisecond, 10*time.Millisecond, 200*time.Millisecond
	degradedSettle = 20 * time.Millisecond
	t.Cleanup(func() {
		buildPollInterval, logGrace, releaseWait, degradedSettle = poll, grace, wait, settle
	})
}

// A project's own secrets. The whole of what these check is that a value goes
// up and nothing comes back down: the CLI has no way to print one, because the
// platform has no way to answer one.

// testSecret is the secret these write, and testSecretPath the suffix its
// writes are recorded under.
const (
	testSecret     = "SMTP_PASSWORD"
	testSecretPath = "/secrets/" + testSecret
)

func TestSecretSetSendsTheValueAndPrintsTheReference(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject

	if code := h.run("secret", "set", testSecret, "--value", "hunter2", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}

	writes := h.platform.sent("PUT", testSecretPath)
	if len(writes) != 1 {
		t.Fatalf("wanted one write, got %d", len(writes))
	}
	sent := struct {
		Value string `json:"value"`
	}{}
	if err := json.Unmarshal([]byte(writes[0].Body), &sent); err != nil {
		t.Fatalf("the body is not JSON: %v", err)
	}
	if sent.Value != "hunter2" {
		t.Fatalf("the value did not travel: %q", sent.Value)
	}
	// The answer is the reference an environment variable is written with,
	// and nothing that could be mistaken for the value.
	if strings.Contains(h.stdout.String(), "hunter2") {
		t.Fatalf("the answer echoed the value: %s", h.stdout.String())
	}
	answer := projectSecret{}
	if err := json.Unmarshal(h.stdout.Bytes(), &answer); err != nil {
		t.Fatalf("stdout is not one JSON document: %v", err)
	}
	if answer.Name != testSecret || answer.Reference.Key != testSecret {
		t.Fatalf("the reference does not name the secret: %+v", answer)
	}
}

func TestSecretSetReadsAValueFromStdinAndAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "value")
	if err := os.WriteFile(path, []byte("from-a-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	if code := h.run("secret", "set", "FROM_FILE", "--value-file", path, "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	// The trailing newline every editor and every `echo` adds is not part of
	// the credential.
	if body := h.platform.sent("PUT", "/secrets/FROM_FILE")[0].Body; !strings.Contains(body, `"from-a-file"`) {
		t.Fatalf("the file's value did not travel, or kept its newline: %s", body)
	}

	piped := newHarness(t)
	piped.env["KITCHEN_PROJECT"] = testProject
	piped.stdin = strings.NewReader("from-stdin\n")
	if code := piped.run("secret", "set", "FROM_STDIN", "--value-stdin", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, piped.stderr.String())
	}
	if body := piped.platform.sent("PUT", "/secrets/FROM_STDIN")[0].Body; !strings.Contains(body, `"from-stdin"`) {
		t.Fatalf("the piped value did not travel: %s", body)
	}
}

// Nothing blocks on a prompt: with no terminal to ask at, the failure names
// the flags that answer the question rather than waiting for somebody.
func TestSecretSetWithNoValueAndNoTerminalFailsNamingTheFlags(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject

	if code := h.run("secret", "set", testSecret, "--json"); code != exitUsage {
		t.Fatalf("exit %d, wanted %d: %s", code, exitUsage, h.stderr.String())
	}
	if writes := h.platform.sent("PUT", testSecretPath); len(writes) != 0 {
		t.Fatalf("a command with no value wrote anyway")
	}
	if !strings.Contains(h.stdout.String(), "--value-stdin") {
		t.Fatalf("the failure does not name a flag that answers it: %s", h.stdout.String())
	}
}

func TestSecretListPrintsNamesAndNoValues(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.secrets = []projectSecret{
		{Name: testSecret, Reference: keyRef{Name: "kitchen-project-secrets", Key: testSecret}},
	}

	if code := h.run("secret", "list", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	answer := list[projectSecret]{}
	if err := json.Unmarshal(h.stdout.Bytes(), &answer); err != nil {
		t.Fatalf("stdout is not one JSON document: %v", err)
	}
	if len(answer.Items) != 1 || answer.Items[0].Name != testSecret {
		t.Fatalf("the listing does not name the secret: %+v", answer.Items)
	}
}

func TestSecretRemoveDeletesAndReadsBackWhatIsLeft(t *testing.T) {
	h := newHarness(t)
	h.env["KITCHEN_PROJECT"] = testProject
	h.platform.secrets = []projectSecret{
		{Name: testSecret, Reference: keyRef{Name: "kitchen-project-secrets", Key: testSecret}},
		{Name: "API_KEY", Reference: keyRef{Name: "kitchen-project-secrets", Key: "API_KEY"}},
	}

	if code := h.run("secret", "rm", testSecret, "--yes", "--json"); code != exitOK {
		t.Fatalf("exit %d, stderr: %s", code, h.stderr.String())
	}
	if deletes := h.platform.sent("DELETE", testSecretPath); len(deletes) != 1 {
		t.Fatalf("wanted one delete, got %d", len(deletes))
	}
	answer := list[projectSecret]{}
	if err := json.Unmarshal(h.stdout.Bytes(), &answer); err != nil {
		t.Fatalf("stdout is not one JSON document: %v", err)
	}
	if len(answer.Items) != 1 || answer.Items[0].Name != "API_KEY" {
		t.Fatalf("what is left was not read back: %+v", answer.Items)
	}
}
