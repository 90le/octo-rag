package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	"github.com/Tencent/WeKnora/cli/internal/config"
	"github.com/Tencent/WeKnora/cli/internal/iostreams"
	sdk "github.com/Tencent/WeKnora/client"
)

func TestCLIEntryPoints(t *testing.T) {
	for _, tc := range []struct{ name, prefix, skills string }{
		{"octo", "OCTO_RAG_", "octo"},
		{"octo-rag", "OCTO_RAG_", "octo"},
		{"weknora", "WEKNORA_", "weknora"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prev := os.Args[0]
			t.Cleanup(func() { os.Args[0] = prev })
			os.Args[0] = filepath.Join("bin", tc.name+".exe")
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv(tc.prefix+"FORMAT", "json")
			t.Setenv(tc.prefix+"AGENT_HELP", "0")
			out, _ := iostreams.SetForTest(t)
			var printed bytes.Buffer
			run := func(args ...string) error {
				t.Helper()
				out.Reset()
				printed.Reset()
				f := cmdutil.New()
				// No network or credential store. A missing gate must fail the test.
				f.Client = func() (*sdk.Client, error) { return nil, nil }
				root := NewRootCmd(f)
				root.SetOut(&printed)
				root.SetArgs(args)
				return root.Execute()
			}
			require.NoError(t, run("--help"))
			assert.Contains(t, printed.String(), tc.name+" profile add")
			assert.Contains(t, printed.String(), tc.prefix+"FORMAT")
			require.NoError(t, run("--version"))
			assert.Contains(t, printed.String(), tc.name+" ")
			require.NoError(t, run("mcp", "serve", "--help"))
			assert.Contains(t, printed.String(), `"command": "`+tc.name+`"`)
			require.NoError(t, run("schema", "kb delete"))
			var schema struct {
				Data commandSchema `json:"data"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &schema))
			assert.Equal(t, "kb delete", schema.Data.Command)
			require.NotNil(t, schema.Data.Risk)
			assert.Equal(t, "kb.delete", schema.Data.Risk.Action)
			require.NotEmpty(t, schema.Data.Examples)
			assert.Equal(t, tc.name+" kb delete kb_abc -y", schema.Data.Examples[0])

			t.Setenv(tc.prefix+"AGENT_HELP", "1")
			require.NoError(t, run("kb", "delete", "--help"))
			var ah cmdutil.AgentHelp
			require.NoError(t, json.Unmarshal(printed.Bytes(), &ah))
			assert.Equal(t, schema.Data.Examples, ah.Examples)

			err := run("kb", "delete", "octo", "--format", "json")
			require.Equal(t, 10, cmdutil.ExitCode(err))
			detail := cmdutil.ErrorToDetail(err)
			assert.Equal(t, []string{tc.name, "kb", "delete", "octo", "-y"}, detail.RetryArgv)
			require.NotNil(t, detail.Risk)
			assert.Equal(t, "kb.delete", detail.Risk.Action)
			assert.Equal(t, "destructive", detail.Risk.Level)

			err = run("kb", "bogus")
			assert.Equal(t, []string{tc.name, "kb", "--help"}, cmdutil.ErrorToDetail(err).RetryArgv)
			err = run("schema", "kbb")
			require.Equal(t, 5, cmdutil.ExitCode(err))
			assert.Equal(t, []string{tc.name, "schema"}, cmdutil.ErrorToDetail(err).RetryArgv)
			detail = cmdutil.ErrorToDetail(cmdutil.NewError(cmdutil.CodeAuthUnauthenticated, "octo user"))
			assert.Equal(t, "octo user", detail.Message)
			assert.Equal(t, []string{tc.name, "auth", "login"}, detail.RetryArgv)
			assert.Contains(t, detail.Hint, tc.name+" auth login")

			dir := t.TempDir()
			path := filepath.Join(dir, tc.skills+"-shared", "SKILL.md")
			require.NoError(t, run("skills", "install", "--dir", dir, "--dry-run"))
			assert.NoFileExists(t, path)
			require.NoError(t, run("skills", "install", "--dir", dir))
			doc, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Contains(t, string(doc), "name: "+tc.skills+"-shared")
			assert.Contains(t, string(doc), tc.name+" auth status")
			assert.Contains(t, string(doc), tc.prefix+"HOST")
			doc, err = os.ReadFile(filepath.Join(dir, tc.skills+"-rag-search", "SKILL.md"))
			require.NoError(t, err)
			assert.Contains(t, string(doc), "name: "+tc.skills+"-rag-search")
			assert.Contains(t, string(doc), tc.skills+"-shared")
			assert.Contains(t, string(doc), tc.name+" search chunks")
		})
	}
}

func TestMixedConnectionStopsBeforeProfileOrProbe(t *testing.T) {
	t.Setenv("OCTO_RAG_API_KEY", "")
	t.Setenv("OCTO_RAG_TOKEN", "example")
	t.Setenv("OCTO_RAG_HOST", "")
	t.Setenv("WEKNORA_HOST", "https://other.example")
	f := &cmdutil.Factory{Config: func() (*config.Config, error) {
		t.Fatal("mixed settings reached profile lookup")
		return nil, nil
	}}
	for _, args := range [][]string{{"doctor"}, {"kb", "list"}, {"link", "--kb", "kb_a", "--dry-run"}} {
		root := NewRootCmd(f)
		root.SetArgs(args)
		err := root.Execute()
		require.Equal(t, 5, cmdutil.ExitCode(err))
		assert.Contains(t, err.Error(), "ambiguous connection settings")
	}
}

// Exercise every command, including future upstream additions. Project links
// (.weknora/), XDG paths and SDK module paths remain compatibility identifiers.
func TestProductHelpUsesOcto(t *testing.T) {
	oldName := regexp.MustCompile(`(?i)(^|[^a-z0-9./_-])weknora([ _]|$)`)
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		labels := []string{c.Short, c.Long, c.Example}
		if ah, ok := cmdutil.AgentHelpFor(c); ok {
			labels = append(labels, ah.UsedFor, ah.Output)
			labels = append(labels, ah.Examples...)
			labels = append(labels, ah.RequiredFlags...)
			labels = append(labels, ah.Warnings...)
		}
		addUsage := func(f *pflag.Flag) { labels = append(labels, f.Usage) }
		c.LocalFlags().VisitAll(addUsage)
		c.PersistentFlags().VisitAll(addUsage)
		for _, label := range labels {
			for _, line := range strings.Split(label, "\n") {
				if oldName.MatchString(line) {
					t.Errorf("%s: use Octo commands and settings in help: %s", c.CommandPath(), line)
				}
			}
		}
		for _, child := range c.Commands() {
			walk(child)
		}
	}
	walk(NewRootCmd(&cmdutil.Factory{}))
}
