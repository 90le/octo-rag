// Package employee exposes only launcher-selected, server-authorized operations.
package employee

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	"github.com/Tencent/WeKnora/cli/internal/iostreams"
)

// NewCmd builds an empty subtree unless a signed employee explicitly opts in.
func NewCmd(f *cmdutil.Factory) *cobra.Command {
	group := &cobra.Command{Use: "employee", Short: "Use delegated employee capabilities"}
	for _, op := range []string{"expert_ask", "team_delegate", "task_get"} {
		if cmdutil.EmployeeToolEnabled(op) {
			group.AddCommand(taskCmd(f, op))
		}
	}
	if cmdutil.EmployeeToolEnabled("artifact_download") {
		group.AddCommand(downloadCmd(f))
	}
	return group
}

func taskCmd(f *cmdutil.Factory, op string) *cobra.Command {
	var in cmdutil.EmployeeRequest
	cmd := &cobra.Command{
		Use: "task <id>", Short: "Read the status and authorized result of a task", Args: cobra.ExactArgs(1),
		Example: "  octo-rag employee task task_1 --format json",
		RunE: func(c *cobra.Command, args []string) error {
			opts, err := cmdutil.CheckFormatFlag(c)
			if err != nil {
				return err
			}
			opts.ResolveDefault(iostreams.IO.IsStdoutTTY())
			cli, err := f.Client()
			if err != nil {
				return err
			}
			in.ID = args[0]
			if op != "task_get" {
				in.Question = args[1]
			}
			task, err := cmdutil.RunEmployeeTask(c.Context(), cli, op, in)
			if err != nil {
				return err
			}
			if opts.WantsJSON() {
				return opts.Emit(iostreams.IO.Out, task, nil)
			}
			_, err = fmt.Fprintf(iostreams.IO.Out, "%s\t%s\n%s\n", task.ID, task.Status, task.Answer)
			if err != nil {
				return err
			}
			for _, file := range task.Artifacts {
				if _, err = fmt.Fprintf(iostreams.IO.Out, "%s\t%s\n", file.ID, file.Name); err != nil {
					return err
				}
			}
			return nil
		},
	}
	if op != "task_get" {
		verb := "ask"
		cmd.Short = "Ask an authorized expert and create a task"
		if op == "team_delegate" {
			verb = "delegate"
			cmd.Short = "Delegate to an authorized team and create a task"
		}
		cmd.Use = verb + " <id> <question>"
		cmd.Args = cobra.ExactArgs(2)
		cmd.Example = "  octo-rag employee " + verb + " approved_id \"What changed?\" --revision 1 --idempotency-key request_1"
		cmd.Flags().Int64Var(&in.Revision, "revision", 0, "Approved expert or team revision")
		cmd.Flags().StringVar(&in.IdempotencyKey, "idempotency-key", "", "Unique request ID, reused only for an identical retry")
		_ = cmd.MarkFlagRequired("revision")
		_ = cmd.MarkFlagRequired("idempotency-key")
	}
	cmdutil.AddFormatFlag(cmd, "id", "status", "answer", "artifacts")
	cmdutil.SetAgentHelp(cmd, cmdutil.AgentHelp{UsedFor: cmd.Short, Output: "data.id, status, answer and optional artifacts", Examples: []string{strings.TrimSpace(cmd.Example)}})
	return cmd
}

func downloadCmd(f *cmdutil.Factory) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use: "download <task-id> <artifact-id>", Short: "Save a task artifact to a new Markdown file", Args: cobra.ExactArgs(2),
		Example: "  octo-rag employee download task_1 file_1 -O report.md",
		RunE: func(c *cobra.Command, args []string) error {
			opts, err := cmdutil.CheckFormatFlag(c)
			if err != nil {
				return err
			}
			opts.ResolveDefault(iostreams.IO.IsStdoutTTY())
			if !filepath.IsLocal(output) || filepath.Base(output) != output || strings.ContainsAny(output, "/\\:\t\n\r") || strings.HasPrefix(output, ".") || !strings.EqualFold(filepath.Ext(output), ".md") {
				return cmdutil.NewError(cmdutil.CodeInputInvalidArgument, "choose a new .md filename in the current directory")
			}
			if _, err = os.Lstat(output); !os.IsNotExist(err) {
				return cmdutil.NewError(cmdutil.CodeLocalFileIO, "choose an unused output filename")
			}
			cli, err := f.Client()
			if err != nil {
				return err
			}
			body, err := cmdutil.EmployeeArtifact(c.Context(), cli, args[0], args[1])
			if err != nil {
				return err
			}
			file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return cmdutil.NewError(cmdutil.CodeLocalFileIO, "cannot create output file; existing files are never overwritten")
			}
			n, writeErr := file.WriteString(body)
			if err = file.Close(); err != nil || writeErr != nil || n != len(body) {
				return cmdutil.NewError(cmdutil.CodeLocalFileIO, "incomplete artifact write; check the output file")
			}
			if opts.WantsJSON() {
				return opts.Emit(iostreams.IO.Out, map[string]any{"path": output, "bytes": n}, nil)
			}
			_, err = fmt.Fprintln(iostreams.IO.Out, output)
			return err
		},
	}
	cmd.Flags().StringVarP(&output, "output", "O", "", "New .md filename in the current directory")
	_ = cmd.MarkFlagRequired("output")
	cmdutil.AddFormatFlag(cmd, "path", "bytes")
	cmdutil.SetAgentHelp(cmd, cmdutil.AgentHelp{UsedFor: cmd.Short, RequiredFlags: []string{"--output"}, Output: "data.path and data.bytes", Examples: []string{strings.TrimSpace(cmd.Example)}})
	return cmd
}
