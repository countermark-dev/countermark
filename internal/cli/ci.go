// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fsx"
	"github.com/countermark-dev/countermark/internal/ui"
)

// The CI pages these commands point to.
const (
	ciDocsGitHub      = "https://countermark.sh/docs/github-actions"
	ciDocsAzure       = "https://countermark.sh/docs/azure-devops"
	ciDocsFabricSP    = "https://countermark.sh/docs/github-actions#fabric-sources-and-service-principals"
	ciFabricSPPage    = "https://learn.microsoft.com/en-us/fabric/data-science/data-agent-service-principal"
	ciFabricSPIdea    = "https://community.fabric.microsoft.com/t5/Fabric-Ideas/Support-Service-Principal-authentication-for-Data-Agents/idi-p/5130727"
	ciDefaultGate     = 75
	ciGitHubPath      = ".github/workflows/countermark.yml"
	ciAzureDevOpsPath = "azure-pipelines-countermark.yml"
)

// ciPlan is what a CI job needs for one config, worked out without
// connecting to anything.
type ciPlan struct {
	Secrets   []string // environment variables the job must get from secrets
	AzureOIDC bool     // sign in with azure/login and the CI's OIDC token
	Problems  []string // things that stop the job from running unattended
	Notes     []string // things to know, that don't stop it
}

// azureKind says whether the agent signs in with Microsoft Entra ID.
func azureKind(kind string) bool {
	return kind == config.KindFabric || kind == config.KindFoundry || kind == config.KindGenie
}

func planCI(cfg *config.Config) ciPlan {
	p := ciPlan{Secrets: cfg.EnvRefs()}
	kind, method := cfg.Agent.Kind, cfg.Auth.Method
	add := func(names ...string) {
		for _, n := range names {
			if !ciHas(p.Secrets, n) {
				p.Secrets = append(p.Secrets, n)
			}
		}
	}
	switch method {
	case "user":
		if azureKind(kind) {
			p.AzureOIDC = true
			p.Problems = append(p.Problems, "auth.method is user, which signs in as a person: a CI job can't. "+
				"Use a service principal with no stored secret: set auth.method: azure-cli and add a federated credential for the CI. See "+ciDocsGitHub)
		} else if kind != config.KindDemo && kind != config.KindHTTP && kind != config.KindMCP {
			p.Problems = append(p.Problems, "auth.method is user, which signs in as a person: a CI job can't. "+
				"Use a key pair or a token from an environment variable.")
		}
	case "azure-cli":
		p.AzureOIDC = true
	case "env":
		if azureKind(kind) {
			add("AZURE_TENANT_ID", "AZURE_CLIENT_ID", "AZURE_CLIENT_SECRET")
		}
	case "token":
		// On Microsoft Entra the token comes from the variables auth names.
		add(tokenEnvVars(cfg.Auth.Settings)...)
	case "databricks-cli":
		add("DATABRICKS_HOST", "DATABRICKS_TOKEN")
		p.Notes = append(p.Notes, "auth.method databricks-cli reads DATABRICKS_HOST and DATABRICKS_TOKEN in CI. A service principal's DATABRICKS_CLIENT_ID and DATABRICKS_CLIENT_SECRET work too.")
	}
	// engine: kql signs in on its own, with engine.kql.auth or the top-level
	// auth. Browser sign-in, its default, can't work in CI.
	if e, ok := cfg.Engine["kql"]; ok {
		m := method
		if a, ok := e["auth"].(map[string]any); ok && a["method"] != nil {
			m = fmt.Sprint(a["method"])
		}
		switch m {
		case "", "user":
			p.AzureOIDC = true
			p.Problems = append(p.Problems, "engine.kql signs in as a person (auth.method user, the default): a CI job can't. "+
				"Set auth: { method: azure-cli } under engine.kql and add a federated credential for the CI. See "+ciDocsGitHub)
		case "azure-cli":
			p.AzureOIDC = true
		case "env":
			add("AZURE_TENANT_ID", "AZURE_CLIENT_ID", "AZURE_CLIENT_SECRET")
		case "token":
			if a, ok := e["auth"].(map[string]any); ok {
				add(tokenEnvVars(a)...)
			}
		}
	}
	if kind == config.KindFabric && method != "user" {
		p.Notes = append(p.Notes, "A Fabric data agent over a semantic model doesn't answer a service principal yet. "+
			"Over a lakehouse it does. Our run: "+ciDocsFabricSP+". Microsoft's page: "+ciFabricSPPage+". "+
			"The community idea: "+ciFabricSPIdea+". Other options: run on a schedule signed in as a user, "+
			"or use a lakehouse or warehouse source. We'll test again when Microsoft updates the preview.")
	}
	return p
}

// tokenEnvVars lists the variables auth.method token reads: the ones
// token_env, sql_token_env and kusto_token_env name, then the ones
// token_env_by_source names, by source.
func tokenEnvVars(auth map[string]any) []string {
	var out []string
	for _, k := range entra.TokenEnvKeys {
		if v, ok := auth[k].(string); ok && v != "" {
			out = append(out, v)
		}
	}
	if by, ok := auth[entra.TokenEnvBySourceKey].(map[string]any); ok {
		srcs := make([]string, 0, len(by))
		for s := range by {
			srcs = append(srcs, s)
		}
		sort.Strings(srcs)
		for _, s := range srcs {
			if v, ok := by[s].(string); ok && v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

var ghSecretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func ciVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	if regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) {
		return v
	}
	return ""
}

// githubWorkflow writes the workflow for countermark-dev/setup-countermark.
func githubWorkflow(p ciPlan, version string, gate int, dir string) string {
	var b strings.Builder
	b.WriteString("# Made by countermark ci init. Docs: " + ciDocsGitHub + "\n")
	b.WriteString("name: countermark\non:\n  pull_request:\n  push:\n    branches: [main]\n\n")
	b.WriteString("permissions:\n  contents: read\n  actions: read          # download the baseline\n  pull-requests: write   # comment on the pull request\n")
	if p.AzureOIDC {
		b.WriteString("  id-token: write        # GitHub's OIDC token for azure/login\n")
	}
	b.WriteString("\njobs:\n  countermark:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v7\n")
	if p.AzureOIDC {
		b.WriteString("      - uses: azure/login@v3\n        with:\n          client-id: ${{ secrets.AZURE_CLIENT_ID }}\n          tenant-id: ${{ secrets.AZURE_TENANT_ID }}\n          allow-no-subscriptions: true\n")
	}
	b.WriteString("      - uses: countermark-dev/setup-countermark@v1\n        with:\n")
	if version != "" {
		b.WriteString("          version: " + version + "\n")
	}
	fmt.Fprintf(&b, "          gate: %d\n          comment: true\n", gate)
	if dir != "." {
		b.WriteString("          working-directory: " + dir + "\n")
	}
	if len(p.Secrets) > 0 {
		b.WriteString("        env:\n")
		for _, s := range p.Secrets {
			fmt.Fprintf(&b, "          %s: ${{ secrets.%s }}\n", s, s)
		}
	}
	return b.String()
}

// azureDevOpsPipeline writes a pipeline that installs Countermark and runs it.
func azureDevOpsPipeline(p ciPlan, version string, gate int, dir string) string {
	var b strings.Builder
	b.WriteString("# Made by countermark ci init. Docs: " + ciDocsAzure + "\n")
	b.WriteString("trigger:\n  branches:\n    include: [main]\n\npool:\n  vmImage: ubuntu-latest\n\n")
	if dir != "." {
		b.WriteString("variables:\n  CM_DIR: " + dir + "\n\n")
	}
	b.WriteString("steps:\n  - script: |\n      curl -fsSL countermark.sh/install | sh\n      echo \"##vso[task.prependpath]$HOME/.local/bin\"\n    displayName: Install Countermark\n")
	if version != "" {
		b.WriteString("    env:\n      CM_VERSION: " + version + "\n")
	}
	b.WriteString("\n")
	wd := ""
	if dir != "." {
		wd = "    workingDirectory: $(CM_DIR)\n"
	}
	if p.AzureOIDC {
		fmt.Fprintf(&b, "  - task: AzureCLI@2\n    displayName: Run Countermark\n    inputs:\n      azureSubscription: countermark   # a service connection with workload identity federation\n"+
			"      scriptType: bash\n      scriptLocation: inlineScript\n      inlineScript: countermark run --gate %d\n", gate)
		if dir != "." {
			b.WriteString("      workingDirectory: $(CM_DIR)\n")
		}
	} else {
		fmt.Fprintf(&b, "  - script: countermark run --gate %d\n    displayName: Run Countermark\n%s", gate, wd)
	}
	if len(p.Secrets) > 0 {
		b.WriteString("    env:\n")
		for _, s := range p.Secrets {
			fmt.Fprintf(&b, "      %s: $(%s)\n", s, s)
		}
	}
	b.WriteString("\n  - script: countermark report --format junit\n    displayName: Export JUnit\n    condition: always()\n" + wd)
	b.WriteString("\n  - task: PublishTestResults@2\n    displayName: Publish test results\n    condition: always()\n    inputs:\n      testResultsFormat: JUnit\n      testResultsFiles: '**/countermark-junit.xml'\n")
	rep := "countermark-report.html"
	if dir != "." {
		rep = "$(CM_DIR)/" + rep
	}
	b.WriteString("\n  - publish: " + rep + "\n    artifact: countermark-report\n    displayName: Upload the report\n    condition: always()\n")
	return b.String()
}

// detectProvider guesses the CI from the repo: Azure DevOps when origin
// points there, GitHub otherwise.
func detectProvider() string {
	out, err := exec.Command("git", "remote", "get-url", "origin").Output()
	if err == nil && (strings.Contains(string(out), "dev.azure.com") || strings.Contains(string(out), "visualstudio.com")) {
		return "azure-devops"
	}
	return "github"
}

func (a *App) ciCmd() *cobra.Command {
	var provider string
	var gate int
	var force, stdout bool
	initCmd := withExamples(&cobra.Command{
		Use:       "ci init",
		Short:     "Writes a CI workflow and lists the secrets it needs",
		Long:      "init writes a GitHub Actions workflow or an Azure DevOps pipeline that runs Countermark on this config, and lists the secrets to add.",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"init"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "init" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: fmt.Sprintf("%q isn't a ci command", args[0]), Why: []string{"ci has one command: init."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "write a workflow with:", Command: "countermark ci init"}}}}
			}
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			switch provider {
			case "", "auto":
				provider = detectProvider()
			case "github", "azure-devops":
			default:
				return &ExitError{Code: ExitConfig, ErrCode: "config", Err: fmt.Errorf("--provider %q isn't known: use github or azure-devops", provider)}
			}
			if gate < 0 || gate > 100 {
				return &ExitError{Code: ExitConfig, ErrCode: "config", Err: fmt.Errorf("--gate is %d: use a number from 0 to 100", gate)}
			}
			if gate == 0 {
				gate = cfg.Score.Gate
				if gate == 0 {
					gate = ciDefaultGate
				}
			}
			dir := ciDir(cfg)
			tests := filepath.Join(filepath.Dir(cfgPathOr(cfg)), cfg.Gen.Tests)
			if _, err := os.Stat(tests); err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "config", Err: fmt.Errorf("there's no tests file at %s: run countermark gen first, then commit it", filepath.ToSlash(tests))}
			}
			p := planCI(cfg)
			for _, s := range p.Secrets {
				if !ghSecretName.MatchString(s) {
					return &ExitError{Code: ExitConfig, ErrCode: "config", Err: fmt.Errorf("${%s} can't be a CI secret name: use letters, digits and underscores", s)}
				}
			}
			version := ciVersion(a.Build.Version)
			body, path, docs := githubWorkflow(p, version, gate, dir), ciGitHubPath, ciDocsGitHub
			if provider == "azure-devops" {
				body, path, docs = azureDevOpsPipeline(p, version, gate, dir), ciAzureDevOpsPath, ciDocsAzure
			}
			if stdout {
				_, err := fmt.Fprint(a.Out, body)
				return err
			}
			if _, err := os.Stat(path); err == nil && !force {
				return &ExitError{Code: ExitConfig, ErrCode: "config", Err: fmt.Errorf("%s is already there: add --force to replace it, or --stdout to see the new one", path)}
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := fsx.WriteAtomic(path, []byte(body)); err != nil {
				return err
			}
			w := a.Out
			fmt.Fprintf(w, "Wrote %s (gate %d).\n", path, gate)
			if len(p.Secrets) > 0 || p.AzureOIDC {
				where := "Add these as Actions secrets (Settings, Secrets and variables, Actions):"
				if provider == "azure-devops" {
					where = "Add these as secret pipeline variables:"
				}
				fmt.Fprintln(w, "\n"+where)
				for _, s := range p.Secrets {
					fmt.Fprintln(w, "  "+s)
				}
				if p.AzureOIDC && provider == "github" {
					fmt.Fprintln(w, "  AZURE_CLIENT_ID and AZURE_TENANT_ID: the service principal's app and directory, with a federated credential for this repo")
				}
				if p.AzureOIDC && provider == "azure-devops" {
					fmt.Fprintln(w, "  None for Azure: make a service connection named countermark with workload identity federation")
				}
			}
			for _, s := range p.Problems {
				fmt.Fprintln(w, "\nFix before the first run: "+s)
			}
			for _, s := range p.Notes {
				fmt.Fprintln(w, "\nNote: "+s)
			}
			fmt.Fprintf(w, "\nCommit countermark.yaml, the tests file and %s. Then check with: countermark doctor --ci\nDocs: %s\n", path, docs)
			return nil
		},
	},
		Example{"Write a GitHub Actions workflow for this config", "countermark ci init"},
		Example{"Write an Azure DevOps pipeline instead", "countermark ci init --provider azure-devops"},
		Example{"See the workflow without writing it", "countermark ci init --stdout"},
		Example{"Fail the job below a score of 90", "countermark ci init --gate 90"},
	)
	initCmd.Flags().StringVar(&provider, "provider", "auto", "github or azure-devops; auto reads the git remote")
	initCmd.Flags().IntVar(&gate, "gate", 0, "fail the job below this score (default: score.gate, or 75)")
	initCmd.Flags().BoolVar(&force, "force", false, "replace a workflow that's already there")
	initCmd.Flags().BoolVar(&stdout, "stdout", false, "print the workflow instead of writing it")
	document(initCmd.Flags(),
		flagDoc{Name: "provider", When: "When the git remote doesn't say which CI you use", Example: "countermark ci init --provider azure-devops"},
		flagDoc{Name: "gate", When: "To fail the job below a score other than score.gate", Example: "countermark ci init --gate 90"},
		flagDoc{Name: "force", When: "To replace a workflow ci init wrote before", Example: "countermark ci init --force"},
		flagDoc{Name: "stdout", When: "To read the workflow first, or add it to one you have", Example: "countermark ci init --stdout"},
	)
	return initCmd
}

func cfgPathOr(cfg *config.Config) string {
	if p := cfg.Path(); p != "" {
		return p
	}
	return "countermark.yaml"
}

// ciDir is the config's folder, relative to the current folder, with
// forward slashes, as a workflow wants it.
func ciDir(cfg *config.Config) string {
	d := filepath.Dir(cfgPathOr(cfg))
	if abs, err := filepath.Abs(d); err == nil {
		if wd, err := os.Getwd(); err == nil {
			if rel, err := filepath.Rel(wd, abs); err == nil && !strings.HasPrefix(rel, "..") {
				d = rel
			}
		}
	}
	return filepath.ToSlash(d)
}

// ciChecks are doctor --ci's checks that need no connection: can this config
// run with nobody there?
func ciChecks(cfg *config.Config, getenv func(string) string) []ciCheck {
	p := planCI(cfg)
	var out []ciCheck
	if len(p.Problems) > 0 {
		out = append(out, ciCheck{Name: "Sign-in works with nobody there", Detail: "auth.method " + cfg.Auth.Method, Fix: strings.Join(p.Problems, " ")})
	} else {
		out = append(out, ciCheck{Name: "Sign-in works with nobody there", OK: true, Detail: "auth.method " + cfg.Auth.Method})
	}
	var missing []string
	for _, s := range p.Secrets {
		if getenv(s) == "" {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		out = append(out, ciCheck{Name: "Secrets are set", Detail: "missing: " + strings.Join(missing, ", "),
			Fix: "Pass each one to the job with env:, from your CI's secrets. See " + ciDocsGitHub})
	} else if len(p.Secrets) > 0 {
		out = append(out, ciCheck{Name: "Secrets are set", OK: true, Detail: strings.Join(p.Secrets, ", ")})
	}
	tests := filepath.Join(filepath.Dir(cfgPathOr(cfg)), cfg.Gen.Tests)
	switch {
	case !fileExists(tests):
		out = append(out, ciCheck{Name: "Tests file is there", Detail: filepath.ToSlash(tests) + " is missing", Fix: "Run countermark gen on your machine, then commit the tests file."})
	case !gitTracked(tests):
		out = append(out, ciCheck{Name: "Tests file is there", Warn: true, Detail: filepath.ToSlash(tests) + " isn't committed", Fix: "Commit it, so the CI job asks the same tests."})
	default:
		out = append(out, ciCheck{Name: "Tests file is there", OK: true, Detail: filepath.ToSlash(tests)})
	}
	for _, n := range p.Notes {
		out = append(out, ciCheck{Name: "Note", Warn: true, Detail: n})
	}
	return out
}

type ciCheck struct {
	Name, Detail, Fix string
	OK, Warn          bool
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// gitTracked says whether git tracks the file. Outside a git repo it says
// yes, as there's nothing to commit to.
func gitTracked(p string) bool {
	err := exec.Command("git", "ls-files", "--error-unmatch", p).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		out, _ := exec.Command("git", "rev-parse", "--is-inside-work-tree").Output()
		return strings.TrimSpace(string(out)) != "true"
	}
	return true
}

func ciHas(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
