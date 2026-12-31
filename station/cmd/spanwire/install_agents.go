package main

// The agents install sets up (Spanwire/station #209): the flags name every agent the station can start besides
// Claude Code, a local one with its model server and model, at install time (ADR 0035's "Set only on the machine"
// decided flags on install). A model server's key is never a flag and never printed: it comes from QWEN_CODE_API_KEY
// or SPANWIRE_OPENCODE_API_KEY, as with spanwire agent, and Claude Code is always one of them, with no flag to leave it
// out.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/Spanwire/cli/station/internal/config"
)

// agentSettings is what install's agent flags hold.
type agentSettings struct {
	qwenURL, qwenModel, qwenCmd string
	ocURL, ocModel, ocCmd       string
	ocAllow                     commandList
	ocImages                    bool
	ocWebSearch                 string
}

// installAgentFlags adds the agents' flags to fs and gives back what they hold. An agent is set up when one of its
// flags is given; without any of them install is as it was, and keepBefore keeps the agents from before.
func installAgentFlags(fs *flag.FlagSet) *agentSettings {
	var s agentSettings
	fs.StringVar(&s.qwenURL, "qwen-code-url", "", "Qwen Code: the model server's OpenAI-compatible API, e.g. http://127.0.0.1:8090/v1 (its key, if the server wants one, in "+QwenKeyEnv+")")
	fs.StringVar(&s.qwenModel, "qwen-code-model", "", "Qwen Code: the model's name on that server")
	fs.StringVar(&s.qwenCmd, "qwen-code", "", "Qwen Code: its command, a name on PATH or a path (default: qwen on PATH)")
	fs.StringVar(&s.ocURL, "opencode-url", "", "OpenCode: the model server's OpenAI-compatible API, e.g. http://127.0.0.1:8090/v1 (its key, if the server wants one, in "+OpenCodeKeyEnv+")")
	fs.StringVar(&s.ocModel, "opencode-model", "", "OpenCode: the model's name on that server")
	fs.StringVar(&s.ocCmd, "opencode", "", "OpenCode: its command, a name on PATH or a path (default: opencode on PATH)")
	fs.Var(&s.ocAllow, "opencode-allow-command", "OpenCode: a command that runs without asking in the work mode, with any arguments (repeat it)")
	fs.BoolVar(&s.ocImages, "opencode-images", false, "OpenCode: the model takes images; without it OpenCode is told that it takes text only")
	fs.StringVar(&s.ocWebSearch, "opencode-web-search", "", "OpenCode: the web search provider's id (e.g. exa); without it OpenCode searches the web nowhere")
	return &s
}

// installAgents checks, confirms and sets the agents install's flags name, into cfg after keepBefore: an agent is
// set up when one of its flags is given, and then its url and its model are both needed, an error naming install's
// own flags when one is missing. The person at the machine confirms each agent as spanwire agent does, with the same
// words, and install calls this before it pairs, uses a set-up key, saves or contacts Spanwire, so a refusal ends the
// install with nothing done. An agent whose flags are not given keeps what keepBefore carried over; removing one stays
// with spanwire agent <id> --off.
func installAgents(cfg *config.Config, name string, s *agentSettings, out io.Writer) error {
	qwen := s.qwenURL != "" || s.qwenModel != "" || s.qwenCmd != ""
	open := s.ocURL != "" || s.ocModel != "" || s.ocCmd != "" || len(s.ocAllow) > 0 || s.ocImages || s.ocWebSearch != ""
	if !qwen && !open {
		return nil // all as today: keepBefore kept the agents from before
	}
	if inSession() {
		return errAgentInSession
	}
	var q *config.QwenCode
	var o *config.OpenCode
	if qwen {
		if err := adminSets(name, "qwen-code"); err != nil {
			return err
		}
		set, err := modelAgentSetting("qwen-code", s.qwenCmd, s.qwenURL, s.qwenModel, os.Getenv(QwenKeyEnv),
			"--qwen-code-url", "--qwen-code-model", "--qwen-code", exec.LookPath)
		if err != nil {
			return err
		}
		if err := set.Check(); err != nil {
			return err
		}
		q = set
	}
	if open {
		if err := adminSets(name, "opencode"); err != nil {
			return err
		}
		set, err := openCodeSetting(s.ocCmd, s.ocURL, s.ocModel, os.Getenv(OpenCodeKeyEnv), s.ocAllow, s.ocImages, s.ocWebSearch,
			exec.LookPath, "--opencode-url", "--opencode-model", "--opencode")
		if err != nil {
			return err
		}
		if err := set.Check(); err != nil {
			return err
		}
		o = set
	}
	if q != nil {
		if err := confirmAgent(name, qwenConfirm(*q)); err != nil {
			return err
		}
	}
	if o != nil {
		if err := confirmAgent(name, openCodeConfirm(*o)); err != nil {
			return err
		}
	}
	if q != nil {
		cfg.QwenCode = q
		fmt.Fprintf(out, "set up Qwen Code with %s at %s\n", q.Model, q.BaseURL)
	}
	if o != nil {
		cfg.OpenCode = o
		fmt.Fprintf(out, "set up OpenCode with %s at %s\n", o.Model, o.BaseURL)
	}
	return nil
}
