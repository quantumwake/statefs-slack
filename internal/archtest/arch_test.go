package archtest

import (
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/quantumwake/statefs-slack"

// pkg is the part of `go list -json` that the rules need.
type pkg struct {
	ImportPath  string
	Standard    bool
	Imports     []string
	TestImports []string
	XTestImport []string `json:"XTestImports"`
}

// load answers every package of the module, by import path.
func load(t *testing.T) map[string]pkg {
	t.Helper()
	out, err := exec.Command("go", "list", "-e", "-json", module+"/...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	all := map[string]pkg{}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for dec.More() {
		var p pkg
		if err := dec.Decode(&p); err != nil {
			t.Fatal(err)
		}
		all[p.ImportPath] = p
	}
	if len(all) < 8 {
		t.Fatalf("go list found %d packages: the test is not looking at the module", len(all))
	}
	return all
}

// imports answers every import of a package: its own, its tests', and
// its external tests'.
func imports(p pkg) []string {
	return slices.Concat(p.Imports, p.TestImports, p.XTestImport)
}

// std tells if an import path is in the standard library: the first path
// element has no dot.
func std(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

func inModule(path string) bool { return path == module || strings.HasPrefix(path, module+"/") }

func under(path, prefix string) bool { return path == prefix || strings.HasPrefix(path, prefix+"/") }

func rel(path string) string { return strings.TrimPrefix(strings.TrimPrefix(path, module), "/") }

const (
	core    = module + "/internal/core"
	coretst = module + "/internal/core/coretest"
	app     = module + "/internal/app"
	cfg     = module + "/internal/config"
	adapter = module + "/internal/adapter"
)

func isAdapter(path string) bool { return under(path, adapter) }

// check applies a rule to every package and every import, and fails the
// test with each violation.
func check(t *testing.T, rule string, applies func(p string) bool, bad func(p, imp string) bool) {
	t.Helper()
	checked := 0
	for path, p := range load(t) {
		if !applies(path) {
			continue
		}
		checked++
		for _, imp := range imports(p) {
			if bad(path, imp) {
				t.Errorf("%s: %s imports %s", rule, rel(path), imp)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("%s: no package matched; the rule checks nothing", rule)
	}
}

// Rule 1: core is pure.
func TestCoreImportsOnlyTheStandardLibrary(t *testing.T) {
	check(t, "rule 1", func(p string) bool { return under(p, core) }, func(p, imp string) bool {
		switch {
		case std(imp):
			return false
		case p == coretst && imp == core:
			return false
		case imp == core:
			return false
		case p == core && imp == coretst:
			return false // core's external tests run the suites on the fakes; coretest imports core, so only a test can import it
		}
		return true // anything else, even another package of the module
	})
}

// Rule 2: app joins core and nothing else.
func TestAppImportsOnlyCore(t *testing.T) {
	check(t, "rule 2", func(p string) bool { return p == app }, func(_, imp string) bool {
		return !std(imp) && imp != core
	})
}

// Rule 3: adapters are islands.
func TestAdaptersImportNoOtherAdapterAppConfigOrCmd(t *testing.T) {
	check(t, "rule 3", isAdapter, func(p, imp string) bool {
		switch {
		case isAdapter(imp):
			return imp != p // a package may import itself in an external test
		case imp == app, under(imp, app), imp == cfg, under(imp, cfg):
			return true
		}
		return under(imp, module+"/cmd")
	})
}

// Rule 4: only cmd builds adapters. test/ may use them.
func TestOnlyCmdImportsAnAdapter(t *testing.T) {
	check(t, "rule 4", func(p string) bool {
		return inModule(p) && !isAdapter(p) && !under(p, module+"/cmd") && !under(p, module+"/test")
	}, func(_, imp string) bool { return isAdapter(imp) })
}

// Rule 5: config knows no adapter and no app.
func TestConfigImportsNoAdapterOrApp(t *testing.T) {
	check(t, "rule 5", func(p string) bool { return p == cfg }, func(_, imp string) bool {
		return isAdapter(imp) || imp == app || under(imp, app)
	})
}

// The rules are not vacuous: they see the imports they are about.
func TestTheRulesSeeTheRealImports(t *testing.T) {
	all := load(t)
	has := func(from, to string) bool { return slices.Contains(imports(all[from]), to) }
	if !has(module+"/cmd/statefs-slack", module+"/internal/adapter/statefs") {
		t.Error("cmd does not import the statefs adapter: the test sees nothing")
	}
	if !has(app, core) || !has(coretst, core) {
		t.Error("app and coretest do not import core: the test sees nothing")
	}
	if !has(module+"/internal/adapter/statefs", coretst) {
		t.Error("the statefs adapter's tests do not import coretest")
	}
	if !has(module+"/internal/adapter/slack", module+"/test/fakeslack") {
		t.Error("the slack adapter's tests do not import fakeslack")
	}
	for _, a := range []string{"postgres", "seal", "gatewayhttp"} {
		if !has(module+"/cmd/statefs-slack", module+"/internal/adapter/"+a) {
			t.Errorf("cmd does not import the %s adapter: the test sees nothing", a)
		}
	}
	if !has(module+"/internal/adapter/postgres", "github.com/jackc/pgx/v5") {
		t.Error("the postgres adapter does not import pgx: the test sees nothing")
	}
	if !has(module+"/internal/adapter/postgres", coretst) || !has(module+"/internal/adapter/seal", coretst) || !has(module+"/internal/adapter/statefs", coretst) {
		t.Error("an adapter's tests do not import coretest")
	}
}

// Rule 6: the database driver stays in the postgres adapter. Core, app and
// every other adapter know a store only as core.Orgs.
func TestOnlyThePostgresAdapterImportsTheDatabaseDriver(t *testing.T) {
	check(t, "rule 6", func(p string) bool { return inModule(p) && p != module+"/internal/adapter/postgres" }, func(_, imp string) bool {
		return strings.HasPrefix(imp, "github.com/jackc/")
	})
}

// Rule 7: the driving adapter of the API knows core and the standard
// library only: no store, no Slack, no directory.
func TestTheGatewayAPIAdapterImportsOnlyCore(t *testing.T) {
	check(t, "rule 7", func(p string) bool { return p == adapter+"/gatewayhttp" }, func(p, imp string) bool {
		return !std(imp) && imp != core && imp != coretst && imp != p // a package's external test imports it
	})
}

// Rule 8: the worker's Supervisor reaches the outside through core ports
// and its own small interfaces: no adapter, and no HTTP client of its own.
func TestTheSupervisorBuildsNothing(t *testing.T) {
	out, err := exec.Command("grep", "-rn", "-E", "NewClient|http\\.Client|sql\\.Open|pgx", "../app/supervisor.go").CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		t.Errorf("app/supervisor.go builds a client or opens a database:\n%s", out)
	case !errors.As(err, &exit) || exit.ExitCode() != 1:
		t.Fatalf("grep could not read app/supervisor.go (the rule checks nothing): %v %s", err, out)
	}
}

// Every port is declared in internal/core/ports.go, and each has a fake
// and a conformance suite.
func TestEveryPortHasAFakeAndASuite(t *testing.T) {
	ports := map[string]struct{ fake, suite string }{
		"Conversations": {"FakeConversations", "Conversations"},
		"Slack":         {"FakeSlack", "Slack"},
		"Journal":       {"FakeJournal", "Journal"},
		"Enroller":      {"FakeEnroller", "Enroller"},
		"KeyStore":      {"FakeKeyStore", "KeyStore"},
		// The gateway's ports (docs/SPEC-0002-hosted.md §2).
		"Orgs":       {"FakeOrgs", "Orgs"},
		"Sealer":     {"FakeSealer", "Sealer"},
		"Admins":     {"FakeAdmins", "Admins"},
		"SlackCheck": {"FakeSlackCheck", "SlackCheck"},
		"BridgeKey":  {"FakeBridgeKey", "BridgeKey"},
		"KeyRevoker": {"FakeRevoker", "KeyRevoker"},
		// Add to Slack (docs/SPEC-0003-add-to-slack.md).
		"Installs":   {"FakeInstalls", "Installs"},
		"Inbox":      {"FakeInbox", "Inbox"},
		"SlackOAuth": {"FakeSlackOAuth", "SlackOAuth"},
	}
	src := func(file string) string {
		out, err := exec.Command("cat", file).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	root := "../core/"
	declared := src(root+"ports.go") + src(root+"gateway.go")
	fakes := src(root+"fake.go") + src(root+"fake_gateway.go")
	suites := src(root+"coretest/conformance.go") + src(root+"coretest/gateway.go") + src(root+"coretest/install.go")
	for name, w := range ports {
		if !strings.Contains(declared, "type "+name+" interface") {
			t.Errorf("port %s is not declared in internal/core/ports.go", name)
		}
		if !strings.Contains(fakes, "type "+w.fake+" struct") {
			t.Errorf("port %s has no fake %s", name, w.fake)
		}
		if !strings.Contains(suites, "func "+w.suite+"(t *testing.T") {
			t.Errorf("port %s has no conformance suite", name)
		}
	}
	// No port is declared anywhere else in core: ports.go and gateway.go
	// hold every interface of the package that is a port.
	if n := strings.Count(declared, " interface {"); n != len(ports) {
		t.Errorf("ports.go and gateway.go declare %d interfaces, the test knows %d ports", n, len(ports))
	}
}
