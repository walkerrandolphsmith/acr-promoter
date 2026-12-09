//go:build helm

// Package helm holds render tests for the Helm charts. They run `helm
// template` and check the manifests, so they need helm on PATH but no
// cluster: `go test -tags helm ./test/helm/` (or `make helm-test`).
package helm

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const (
	issuer       = "https://oidc.example.com/issuer"
	sourceACR    = "/subscriptions/22222222-2222-2222-2222-222222222222/resourceGroups/rg-registry/providers/Microsoft.ContainerRegistry/registries/exampledev"
	destACR      = "/subscriptions/33333333-3333-3333-3333-333333333333/resourceGroups/rg-registry/providers/Microsoft.ContainerRegistry/registries/exampleprod"
	identityNS   = "crossplane-system"
	releaseName  = "idp"
	defaultSubj  = "system:serviceaccount:acr-promoter:acr-promoter"
	defaultCreds = "acr-promoter-acr-promoter"
)

// required are the values without which the chart refuses to render.
var required = []string{
	"oidcIssuerUrl=" + issuer,
	"source.registryId=" + sourceACR,
	"destination.registryId=" + destACR,
	"destination.resourceGroupName=rg-acr-promoter",
	"destination.location=westeurope",
}

type object map[string]any

func (o object) str(path ...string) string {
	v, _ := o.get(path...).(string)
	return v
}

func (o object) get(path ...string) any {
	var cur any = map[string]any(o)
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[p]
	}
	return cur
}

func (o object) name() string { return o.str("metadata", "name") }

func chartDir(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "charts", "acr-promoter-identity-crossplane")
}

// render runs helm template with the given --set values (and -f files given
// as "-f=<path>") and returns the objects, or the error output.
func render(t *testing.T, args ...string) ([]object, string, error) {
	t.Helper()
	cmd := []string{"template", releaseName, chartDir(t), "-n", identityNS}
	for _, a := range args {
		if f, ok := strings.CutPrefix(a, "-f="); ok {
			cmd = append(cmd, "-f", f)
			continue
		}
		cmd = append(cmd, "--set", a)
	}
	var stdout, stderr bytes.Buffer
	c := exec.Command("helm", cmd...)
	c.Stdout, c.Stderr = &stdout, &stderr
	if err := c.Run(); err != nil {
		return nil, stderr.String(), err
	}
	var objs []object
	for _, doc := range strings.Split(stdout.String(), "\n---") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("parse rendered manifest: %v\n%s", err, doc)
		}
		if len(o) > 0 {
			objs = append(objs, o)
		}
	}
	return objs, "", nil
}

func mustRender(t *testing.T, args ...string) []object {
	t.Helper()
	objs, stderr, err := render(t, args...)
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr)
	}
	return objs
}

func byKind(objs []object, apiGroupPrefix, kind string) []object {
	var out []object
	for _, o := range objs {
		if o.str("kind") == kind && strings.HasPrefix(o.str("apiVersion"), apiGroupPrefix+".") {
			out = append(out, o)
		}
	}
	return out
}

func one(t *testing.T, objs []object, apiGroupPrefix, kind string) object {
	t.Helper()
	found := byKind(objs, apiGroupPrefix, kind)
	if len(found) != 1 {
		t.Fatalf("want one %s %s, got %d", apiGroupPrefix, kind, len(found))
	}
	return found[0]
}

func TestBothSidesMatchTerraformModules(t *testing.T) {
	objs := mustRender(t, append(required,
		"source.servicePrincipalObjectId=55555555-5555-5555-5555-555555555555",
		"destination.principalId=66666666-6666-6666-6666-666666666666",
	)...)
	if len(objs) != 7 {
		t.Fatalf("want 7 managed resources, got %d", len(objs))
	}
	for _, o := range objs {
		if !strings.HasSuffix(o.str("apiVersion"), ".m.upbound.io/v1beta1") {
			t.Errorf("%s: apiVersion %s is not a namespaced v1beta1 managed resource", o.name(), o.str("apiVersion"))
		}
		if o.str("metadata", "namespace") != identityNS {
			t.Errorf("%s: namespace %q, want the release namespace", o.name(), o.str("metadata", "namespace"))
		}
		if o.str("spec", "providerConfigRef", "kind") != "ClusterProviderConfig" {
			t.Errorf("%s: providerConfigRef.kind %q", o.name(), o.str("spec", "providerConfigRef", "kind"))
		}
		if o.get("spec", "managementPolicies") != nil {
			t.Errorf("%s: managementPolicies rendered without being set", o.name())
		}
	}

	// terraform/modules/source
	app := one(t, objs, "applications.azuread", "Application")
	if got := app.str("spec", "forProvider", "displayName"); got != "acr-promoter-source-reader" {
		t.Errorf("app displayName %q", got)
	}
	if got := app.str("spec", "forProvider", "signInAudience"); got != "AzureADMyOrg" {
		t.Errorf("app signInAudience %q", got)
	}
	sp := one(t, objs, "serviceprincipals.azuread", "Principal")
	if got := sp.str("spec", "forProvider", "clientIdRef", "name"); got != app.name() {
		t.Errorf("service principal clientIdRef %q, want %q", got, app.name())
	}
	appFIC := one(t, objs, "applications.azuread", "FederatedIdentityCredential")
	if got := appFIC.str("spec", "forProvider", "applicationIdRef", "name"); got != app.name() {
		t.Errorf("app federated credential applicationIdRef %q, want %q", got, app.name())
	}
	checkFederation(t, appFIC, "audiences")
	if got := appFIC.str("spec", "forProvider", "displayName"); got != defaultCreds {
		t.Errorf("app federated credential displayName %q, want %q", got, defaultCreds)
	}
	for _, o := range []object{app, sp, appFIC} {
		if got := o.str("spec", "providerConfigRef", "name"); got != "acr-promoter-source" {
			t.Errorf("%s: providerConfigRef %q", o.name(), got)
		}
	}

	// terraform/modules/destination
	uai := one(t, objs, "managedidentity.azure", "UserAssignedIdentity")
	for field, want := range map[string]string{"name": "id-acr-promoter", "resourceGroupName": "rg-acr-promoter", "location": "westeurope"} {
		if got := uai.str("spec", "forProvider", field); got != want {
			t.Errorf("identity %s %q, want %q", field, got, want)
		}
	}
	uaiFIC := one(t, objs, "managedidentity.azure", "FederatedIdentityCredential")
	if got := uaiFIC.str("spec", "forProvider", "parentIdRef", "name"); got != uai.name() {
		t.Errorf("identity federated credential parentIdRef %q, want %q", got, uai.name())
	}
	if got := uaiFIC.str("metadata", "annotations", "crossplane.io/external-name"); got != defaultCreds {
		t.Errorf("identity federated credential external name %q, want %q", got, defaultCreds)
	}
	checkFederation(t, uaiFIC, "audience")
	for _, o := range []object{uai, uaiFIC} {
		if got := o.str("spec", "providerConfigRef", "name"); got != "acr-promoter-destination" {
			t.Errorf("%s: providerConfigRef %q", o.name(), got)
		}
	}

	roles := map[string]object{}
	for _, ra := range byKind(objs, "authorization.azure", "RoleAssignment") {
		roles[ra.str("spec", "forProvider", "roleDefinitionName")] = ra
	}
	checkRole(t, roles["AcrPull"], "55555555-5555-5555-5555-555555555555", sourceACR, "acr-promoter-source")
	checkRole(t, roles["AcrPush"], "66666666-6666-6666-6666-666666666666", destACR, "acr-promoter-destination")
}

func checkFederation(t *testing.T, fic object, audienceField string) {
	t.Helper()
	if got := fic.str("spec", "forProvider", "issuer"); got != issuer {
		t.Errorf("%s: issuer %q", fic.name(), got)
	}
	if got := fic.str("spec", "forProvider", "subject"); got != defaultSubj {
		t.Errorf("%s: subject %q, want %q", fic.name(), got, defaultSubj)
	}
	aud, _ := fic.get("spec", "forProvider", audienceField).([]any)
	if len(aud) != 1 || aud[0] != "api://AzureADTokenExchange" {
		t.Errorf("%s: %s %v", fic.name(), audienceField, aud)
	}
}

func checkRole(t *testing.T, ra object, principal, scope, providerConfig string) {
	t.Helper()
	if ra == nil {
		t.Fatalf("role assignment for %s missing", scope)
	}
	fp := func(f string) string { return ra.str("spec", "forProvider", f) }
	if fp("principalId") != principal || fp("scope") != scope || fp("principalType") != "ServicePrincipal" {
		t.Errorf("%s: principalId %q scope %q principalType %q", ra.name(), fp("principalId"), fp("scope"), fp("principalType"))
	}
	if got := ra.str("spec", "providerConfigRef", "name"); got != providerConfig {
		t.Errorf("%s: providerConfigRef %q, want %q", ra.name(), got, providerConfig)
	}
}

func TestRoleAssignmentsWaitForPrincipalIDs(t *testing.T) {
	// helm template has no cluster, so lookup finds nothing.
	objs := mustRender(t, required...)
	if n := len(byKind(objs, "authorization.azure", "RoleAssignment")); n != 0 {
		t.Fatalf("want no role assignments without principal IDs, got %d", n)
	}
	if len(objs) != 5 {
		t.Fatalf("want the 5 identity resources, got %d", len(objs))
	}
}

func TestSourceOnly(t *testing.T) {
	objs := mustRender(t,
		"oidcIssuerUrl="+issuer,
		"source.registryId="+sourceACR,
		"destination.enabled=false",
		"source.providerConfigRef.kind=ProviderConfig",
		"source.providerConfigRef.azuread=tenant-a-graph",
		"source.providerConfigRef.azure=tenant-a-arm",
		"source.servicePrincipalObjectId=55555555-5555-5555-5555-555555555555",
		"source.roleDefinitionName=Container Registry Repository Reader",
		"source.additionalRoleDefinitionNames[0]=Container Registry Repository Catalog Lister",
		"source.additionalRoleDefinitionNames[1]=Container Registry Repository Reader",
		"serviceAccount.namespace=promotion",
		"serviceAccount.name=promoter",
	)
	for _, o := range objs {
		if strings.HasPrefix(o.str("apiVersion"), "managedidentity.") {
			t.Errorf("destination resource %s rendered with destination.enabled=false", o.name())
		}
		if o.str("spec", "providerConfigRef", "kind") != "ProviderConfig" {
			t.Errorf("%s: providerConfigRef.kind %q", o.name(), o.str("spec", "providerConfigRef", "kind"))
		}
		want := "tenant-a-graph"
		if strings.HasPrefix(o.str("apiVersion"), "authorization.") {
			want = "tenant-a-arm"
		}
		if got := o.str("spec", "providerConfigRef", "name"); got != want {
			t.Errorf("%s: providerConfigRef %q, want %q", o.name(), got, want)
		}
	}
	ras := byKind(objs, "authorization.azure", "RoleAssignment")
	if len(ras) != 2 {
		t.Fatalf("want 2 role assignments (duplicates dropped), got %d", len(ras))
	}
	names := map[string]bool{}
	for _, ra := range ras {
		names[ra.name()] = true
	}
	for _, n := range []string{"idp-source-container-registry-repository-reader", "idp-source-container-registry-repository-catalog-lister"} {
		if !names[n] {
			t.Errorf("missing role assignment %s, got %v", n, names)
		}
	}
	fic := one(t, objs, "applications.azuread", "FederatedIdentityCredential")
	if got := fic.str("spec", "forProvider", "subject"); got != "system:serviceaccount:promotion:promoter" {
		t.Errorf("subject %q", got)
	}
	if got := fic.str("spec", "forProvider", "displayName"); got != "promotion-promoter" {
		t.Errorf("displayName %q", got)
	}
}

func TestDestinationOnly(t *testing.T) {
	objs := mustRender(t,
		"oidcIssuerUrl="+issuer,
		"source.enabled=false",
		"destination.registryId="+destACR,
		"destination.resourceGroupName=rg",
		"destination.location=westeurope",
		"destination.federatedCredentialName=promoter-prod",
	)
	if len(objs) != 2 {
		t.Fatalf("want the identity and its federated credential, got %d objects", len(objs))
	}
	for _, o := range objs {
		if !strings.HasPrefix(o.str("apiVersion"), "managedidentity.azure.") {
			t.Errorf("unexpected %s %s", o.str("apiVersion"), o.str("kind"))
		}
	}
	fic := one(t, objs, "managedidentity.azure", "FederatedIdentityCredential")
	if got := fic.str("metadata", "annotations", "crossplane.io/external-name"); got != "promoter-prod" {
		t.Errorf("external name %q", got)
	}
}

func TestClusterScope(t *testing.T) {
	objs := mustRender(t, append(required,
		"apiScope=cluster",
		"source.servicePrincipalObjectId=55555555-5555-5555-5555-555555555555",
		"destination.principalId=66666666-6666-6666-6666-666666666666",
		"managementPolicies[0]=Observe",
		"managementPolicies[1]=Create",
		"commonLabels.team=platform",
		"commonAnnotations.owner=platform",
	)...)
	want := map[string]string{
		"Application":                 "applications.azuread.upbound.io/v1beta2",
		"Principal":                   "serviceprincipals.azuread.upbound.io/v1beta2",
		"UserAssignedIdentity":        "managedidentity.azure.upbound.io/v1beta1",
		"RoleAssignment":              "authorization.azure.upbound.io/v1beta1",
		"FederatedIdentityCredential": ".upbound.io/v1beta1",
	}
	for _, o := range objs {
		if !strings.HasSuffix(o.str("apiVersion"), want[o.str("kind")]) || strings.Contains(o.str("apiVersion"), ".m.") {
			t.Errorf("%s: apiVersion %s", o.name(), o.str("apiVersion"))
		}
		if o.get("metadata", "namespace") != nil {
			t.Errorf("%s: cluster-scoped resource has a namespace", o.name())
		}
		if o.get("spec", "providerConfigRef", "kind") != nil {
			t.Errorf("%s: cluster-scoped providerConfigRef has a kind", o.name())
		}
		if mp, _ := o.get("spec", "managementPolicies").([]any); len(mp) != 2 {
			t.Errorf("%s: managementPolicies %v", o.name(), mp)
		}
		if o.str("metadata", "labels", "team") != "platform" || o.str("metadata", "annotations", "owner") != "platform" {
			t.Errorf("%s: common labels or annotations missing", o.name())
		}
	}
}

func TestCIValuesRender(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(chartDir(t), "ci", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no ci values files: %v", err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			if objs := mustRender(t, "-f="+f); len(objs) == 0 {
				t.Fatal("rendered nothing")
			}
		})
	}
}

func TestRefusesBadValues(t *testing.T) {
	cases := map[string]struct {
		set  []string
		want string
	}{
		"no issuer":          {set: required[1:], want: "oidcIssuerUrl is required"},
		"http issuer":        {set: append([]string{"oidcIssuerUrl=http://x"}, required[1:]...), want: "https:// URL"},
		"nothing enabled":    {set: append(required, "source.enabled=false", "destination.enabled=false"), want: "enable source.enabled"},
		"bad scope":          {set: append(required, "apiScope=global"), want: "apiScope must be namespaced or cluster"},
		"no source registry": {set: append(required, "source.registryId="), want: "source.registryId is required"},
		"registry name only": {set: append(required, "source.registryId=exampledev"), want: "registry resource ID"},
		"no location":        {set: append(required, "destination.location="), want: "destination.location is required"},
		"no resource group":  {set: append(required, "destination.resourceGroupName="), want: "destination.resourceGroupName is required"},
		"bad config kind":    {set: append(required, "destination.providerConfigRef.kind=Secret"), want: "destination.providerConfigRef.kind"},
		"no source config":   {set: append(required, "source.providerConfigRef.azuread="), want: "source.providerConfigRef.azuread"},
		"no service account": {set: append(required, "serviceAccount.name="), want: "serviceAccount.namespace and serviceAccount.name"},
		"disabled side ok":   {set: []string{"oidcIssuerUrl=" + issuer, "source.enabled=false", "destination.registryId=" + destACR, "destination.resourceGroupName=rg", "destination.location=x"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := render(t, tc.set...)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected failure: %s", stderr)
				}
				return
			}
			if err == nil || !strings.Contains(stderr, tc.want) {
				t.Fatalf("want failure containing %q, got err=%v\n%s", tc.want, err, stderr)
			}
		})
	}
}
