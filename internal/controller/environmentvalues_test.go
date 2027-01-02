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
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kitchenv1alpha1 "github.com/Bermos/Kitchen/api/v1alpha1"
)

const ownStaging = "ownvalues-staging"

func ownValuesRelease(vars ...kitchenv1alpha1.EnvVar) *kitchenv1alpha1.Release {
	return &kitchenv1alpha1.Release{
		ObjectMeta: metav1.ObjectMeta{Name: "ownvalues-rel-1", Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.ReleaseSpec{
			ProjectRef:     kitchenv1alpha1.LocalObjectReference{Name: "ownvalues"},
			ConfigSnapshot: kitchenv1alpha1.ConfigSnapshot{Env: vars},
		},
	}
}

func ownValuesEnvironment(name string, kind kitchenv1alpha1.EnvironmentType) *kitchenv1alpha1.Environment {
	return &kitchenv1alpha1.Environment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: PlatformNamespace},
		Spec: kitchenv1alpha1.EnvironmentSpec{
			ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "ownvalues"}, Type: kind,
		},
	}
}

// One release, three environments: staging reads what was set for it — another
// claim, a literal in place of a secret — and the others never see it.
func TestAnEnvironmentReadsItsOwnValue(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := kitchenv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	claim := func(name string) *kitchenv1alpha1.ResourceClaim {
		return &kitchenv1alpha1.ResourceClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: PlatformNamespace},
			Spec: kitchenv1alpha1.ResourceClaimSpec{
				ProjectRef: kitchenv1alpha1.LocalObjectReference{Name: "ownvalues"}, Type: kitchenv1alpha1.ClaimTypePostgres},
			Status: kitchenv1alpha1.ResourceClaimStatus{SecretName: name + "-binding", PreviewMode: "shared"},
		}
	}
	reconciler := &EnvironmentReconciler{Scheme: scheme, Client: fake.NewClientBuilder().
		WithScheme(scheme).WithObjects(claim("db"), claim("staging-db")).Build()}

	url := func(name string) *kitchenv1alpha1.ResourceClaimKeySelector {
		return &kitchenv1alpha1.ResourceClaimKeySelector{Name: name, Key: "url"}
	}
	release := ownValuesRelease(
		kitchenv1alpha1.EnvVar{Name: "DATABASE_URL", FromResourceClaim: url("db"),
			Environments: []kitchenv1alpha1.EnvironmentEnvVar{{Name: ownStaging, FromResourceClaim: url("staging-db")}}},
		kitchenv1alpha1.EnvVar{Name: "API_KEY",
			SecretRef:    &kitchenv1alpha1.SecretKeySelector{Name: "live", Key: "key"},
			Environments: []kitchenv1alpha1.EnvironmentEnvVar{{Name: ownStaging, Value: "test-key"}}},
	)

	for _, test := range []struct {
		env     *kitchenv1alpha1.Environment
		binding string
		literal string
	}{
		{ownValuesEnvironment(ownStaging, kitchenv1alpha1.EnvironmentStage), "staging-db-binding", "test-key"},
		{ownValuesEnvironment("ownvalues-production", kitchenv1alpha1.EnvironmentProduction), "db-binding", ""},
		{ownValuesEnvironment(ownStaging, kitchenv1alpha1.EnvironmentPreview), "db-binding", ""},
	} {
		vars, _, requeue, err := reconciler.resolveEnv(context.Background(), test.env, release, "app-ownvalues")
		if err != nil || requeue {
			t.Fatalf("%s: requeue %v, err %v", test.env.Spec.Type, requeue, err)
		}
		byName := map[string]corev1.EnvVar{}
		for _, v := range vars {
			byName[v.Name] = v
		}
		if got := byName["DATABASE_URL"].ValueFrom.SecretKeyRef.Name; got != test.binding {
			t.Errorf("%s reads %q, want %q", test.env.Spec.Type, got, test.binding)
		}
		if got := byName["API_KEY"]; got.Value != test.literal || (got.ValueFrom == nil) != (test.literal != "") {
			t.Errorf("%s reads API_KEY from %+v", test.env.Spec.Type, got)
		}
	}
}

// The rollback that would put staging on production's database.
func TestAReleaseOlderThanAnEnvironmentsValueIsRefused(t *testing.T) {
	own := []kitchenv1alpha1.EnvironmentEnvVar{{Name: ownStaging, Value: "postgres://staging"}}
	project := &kitchenv1alpha1.Project{Spec: kitchenv1alpha1.ProjectSpec{Env: []kitchenv1alpha1.EnvVar{
		{Name: "DATABASE_URL", Value: "postgres://production", Environments: own}}}}
	older := ownValuesRelease(kitchenv1alpha1.EnvVar{Name: "DATABASE_URL", Value: "postgres://production"})
	staging := ownValuesEnvironment(ownStaging, kitchenv1alpha1.EnvironmentStage)

	err := checkEnvironmentValues(project, staging, older)
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "Redeploy") {
		t.Fatalf("want a refusal naming the variable and the way out, got %v", err)
	}

	running := staging.DeepCopy()
	running.Status.ObservedRelease = older.Name
	for name, allowed := range map[string]error{
		"the release it already runs": checkEnvironmentValues(project, running, older),
		"production": checkEnvironmentValues(project,
			ownValuesEnvironment("ownvalues-production", kitchenv1alpha1.EnvironmentProduction), older),
		"a release that carries it": checkEnvironmentValues(project, staging,
			ownValuesRelease(project.Spec.Env...)),
		"a release without the variable": checkEnvironmentValues(project, staging, ownValuesRelease()),
	} {
		if allowed != nil {
			t.Errorf("%s was refused: %v", name, allowed)
		}
	}
}

func TestAnEnvironmentsSecretIsHeldToTheSameRule(t *testing.T) {
	err := CheckEnvSecretRefs([]kitchenv1alpha1.EnvVar{{Name: "STOLEN", Value: "x",
		Environments: []kitchenv1alpha1.EnvironmentEnvVar{{Name: ownStaging,
			SecretRef: &kitchenv1alpha1.SecretKeySelector{Name: gitSecretName("github"), Key: "token"}}}}})
	if err == nil {
		t.Fatal("an environment's own value named one of the platform's secrets and passed")
	}
}
