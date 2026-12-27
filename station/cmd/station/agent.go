package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/service"
	"github.com/Spanwire/station/station/internal/station"
)

// QwenKeyEnv holds the model server's key for station agent qwen-code: never a flag, which
// other users of the machine could read in the process list.
const QwenKeyEnv = "QWEN_CODE_API_KEY"

// OpenCodeKeyEnv holds the model server's key for station agent opencode, as QwenKeyEnv.
const OpenCodeKeyEnv = "STATION_OPENCODE_API_KEY"

// confirmAgent asks the person before the station's sessions may run an agent that sends their code to a model
// server (ADR 0035), as folder add asks before a folder (ADR 0025); tests replace it.
var confirmAgent = confirmAgentWith

// errAgentInSession refuses station agent where a session of the station runs it.
var errAgentInSession = errors.New("agent can't run inside a session the station started: the person at this machine runs it in a terminal of their own")

// agentCmd sets up, removes and lists the agents the station's driven sessions can run besides Claude Code, on this
// machine only (ADR 0035): no command from Spanwire can, since whoever sets the model server's address decides where
// the sessions' code is sent (V13). It changes the configuration file; the station uses it from its next start.
//
//	station agent list
//	station agent qwen-code --url <model server> --model <model> [--command <qwen>]   (the key in QWEN_CODE_API_KEY)
//	station agent qwen-code --off
//	station agent opencode --url <model server> --model <model> [--command <opencode>] [--allow-command "<command>"]… [--images] [--web-search <id>]   (the key in STATION_OPENCODE_API_KEY)
//	station agent opencode --off
func agentCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("agent needs list, qwen-code or opencode")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("agent "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	url := fs.String("url", "", "the model server's OpenAI-compatible API, e.g. http://127.0.0.1:8090/v1")
	model := fs.String("model", "", "the model's name on that server")
	command := fs.String("command", "", "the agent's command, a name on PATH or a path (default: qwen or opencode on PATH)")
	off := fs.Bool("off", false, "remove the agent: new sessions can no longer run it")
	var allow commandList
	fs.Var(&allow, "allow-command", "opencode: a command that runs without asking in the work mode, with any arguments (repeat it)")
	images := fs.Bool("images", false, "opencode: the model takes images; without it OpenCode is told that it takes text only")
	webSearch := fs.String("web-search", "", "opencode: the web search provider's id (e.g. exa); without it OpenCode searches the web nowhere")
	pos, err := parseInterleaved(fs, args)
	if err != nil {
		return fmt.Errorf("agent %s: %w", sub, err)
	}
	if err := resolve(); err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("agent %s takes no %q", sub, pos[0])
	}
	switch sub {
	case "list":
		return listAgents(*name, *cfgPath, out)
	case "qwen-code", "opencode":
	default:
		return fmt.Errorf("agent %s: use list, qwen-code or opencode", sub)
	}
	if inSession() {
		return errAgentInSession
	}
	if err := adminSets(*name, sub); err != nil {
		return err
	}
	switch {
	case sub == "opencode" && *off:
		return removeOpenCode(*name, *cfgPath, out)
	case sub == "opencode":
		return setOpenCode(*name, *cfgPath, *command, *url, *model, allow, *images, *webSearch, out)
	case len(allow) > 0:
		return errors.New("agent qwen-code takes no --allow-command")
	case *images:
		return errors.New("agent qwen-code takes no --images")
	case *webSearch != "":
		return errors.New("agent qwen-code takes no --web-search")
	case *off:
		return removeQwen(*name, *cfgPath, out)
	}
	return setQwen(*name, *cfgPath, *command, *url, *model, out)
}

// commandList is a flag given once per command.
type commandList []string

func (c *commandList) String() string {
	return strings.Join(*c, ", ")
}

func (c *commandList) Set(v string) error {
	*c = append(*c, strings.TrimSpace(v))
	return nil
}

// removeOpenCode takes OpenCode out of the configuration at cfgPath.
func removeOpenCode(name, cfgPath string, out io.Writer) error {
	if err := config.SetOpenCode(cfgPath, home(), nil); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed OpenCode; the station offers it no more once its service %s restarts\n", service.Name(name))
	return nil
}

// setOpenCode sets OpenCode up in the configuration at cfgPath, with the commands its work mode may run without
// asking, whether its model takes images and which provider it searches the web through (empty: nowhere), once the
// person at the machine confirmed it.
func setOpenCode(name, cfgPath, command, url, model string, allow []string, images bool, webSearch string, out io.Writer) error {
	o, err := openCodeSetting(command, url, model, os.Getenv(OpenCodeKeyEnv), allow, images, webSearch, exec.LookPath, "--url", "--model", "--command")
	if err != nil {
		return err
	}
	if err := o.Check(); err != nil {
		return err
	}
	if err := confirmAgent(name, openCodeConfirm(*o)); err != nil {
		return err
	}
	if err := config.SetOpenCode(cfgPath, home(), o); err != nil {
		return err
	}
	fmt.Fprintf(out, "set up OpenCode with %s at %s; the station offers it once its service %s restarts\n", o.Model, o.BaseURL, service.Name(name))
	return nil
}

// removeQwen takes Qwen Code out of the configuration at cfgPath.
func removeQwen(name, cfgPath string, out io.Writer) error {
	if err := config.SetQwenCode(cfgPath, home(), nil); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed Qwen Code; the station offers it no more once its service %s restarts\n", service.Name(name))
	return nil
}

// setQwen sets Qwen Code up in the configuration at cfgPath, once the person at the machine confirmed it.
func setQwen(name, cfgPath, command, url, model string, out io.Writer) error {
	q, err := qwenSetting(command, url, model, os.Getenv(QwenKeyEnv), exec.LookPath)
	if err != nil {
		return err
	}
	if err := q.Check(); err != nil {
		return err
	}
	if err := confirmAgent(name, qwenConfirm(*q)); err != nil {
		return err
	}
	if err := config.SetQwenCode(cfgPath, home(), q); err != nil {
		return err
	}
	fmt.Fprintf(out, "set up Qwen Code with %s at %s; the station offers it once its service %s restarts\n", q.Model, q.BaseURL, service.Name(name))
	return nil
}

// qwenSetting is Qwen Code's setting from the flags: its command found on PATH when not a path, the server and the
// model required.
func qwenSetting(command, url, model, key string, lookPath func(string) (string, error)) (*config.QwenCode, error) {
	return modelAgentSetting("qwen-code", command, url, model, key, "--url", "--model", "--command", lookPath)
}

// openCodeSetting is OpenCode's setting from the flags: its command found on PATH when not a path, the server and
// the model required, the commands its work mode may run without asking, whether its model takes images and which
// provider it searches the web through (empty: nowhere). The errors name the flags the caller's command gives them.
func openCodeSetting(command, url, model, key string, allow []string, images bool, webSearch string, lookPath func(string) (string, error), urlFlag, modelFlag, cmdFlag string) (*config.OpenCode, error) {
	s, err := modelAgentSetting("opencode", command, url, model, key, urlFlag, modelFlag, cmdFlag, lookPath)
	if err != nil {
		return nil, err
	}
	return &config.OpenCode{QwenCode: *s, AllowCommands: allow, Images: images, WebSearch: webSearch}, nil
}

// qwenConfirm is the sentence the person at the machine confirms for Qwen Code (ADR 0035), as station agent words it.
func qwenConfirm(q config.QwenCode) string {
	return "Qwen Code (" + q.Command + "), which sends their code to " + q.BaseURL + " (model " + q.Model + ")"
}

// openCodeConfirm is the sentence the person at the machine confirms for OpenCode (ADR 0036), as station agent words it.
func openCodeConfirm(o config.OpenCode) string {
	what := "OpenCode (" + o.Command + "), which sends their code to " + o.BaseURL + " (model " + o.Model + ")"
	if len(o.AllowCommands) > 0 {
		what += " and runs " + strings.Join(o.AllowCommands, ", ") + " without asking"
	}
	if o.WebSearch != "" {
		what += " and searches the web through " + o.WebSearch
	}
	return what
}

// agentPrograms are the agents that ask a model server: their default command and how to install it.
var agentPrograms = map[string]struct{ command, install string }{
	"qwen-code": {"qwen", "install Qwen Code (npm install -g @qwen-code/qwen-code)"},
	"opencode":  {"opencode", "install OpenCode " + driver.OpenCodeMinVersion + " (its release archive from github.com/anomalyco/opencode)"},
}

// modelAgentSetting is the setting of an agent that asks a model server, from the flags: its command found on PATH
// when not a path, the server and the model required. The errors name the flags the caller's command gives them
// (urlFlag, modelFlag, cmdFlag), so station agent and install each name their own.
func modelAgentSetting(id, command, url, model, key, urlFlag, modelFlag, cmdFlag string, lookPath func(string) (string, error)) (*config.QwenCode, error) {
	if url == "" || model == "" {
		return nil, fmt.Errorf("%s needs %s (the model server's OpenAI-compatible API) and %s", id, urlFlag, modelFlag)
	}
	program := agentPrograms[id]
	if command == "" {
		command = program.command
	}
	if !strings.Contains(command, "/") {
		p, err := lookPath(command)
		if err != nil {
			return nil, fmt.Errorf("%s is not on PATH: %s, or pass %s", command, program.install, cmdFlag)
		}
		command = p
	}
	abs, err := filepath.Abs(command)
	if err != nil {
		return nil, err
	}
	return &config.QwenCode{Command: abs, BaseURL: url, Model: model, APIKey: key}, nil
}

// listAgents prints the agents the station's sessions can run, one per line: Claude Code, and Qwen Code with its
// server and model (never its key). Qwen Code the station does not offer, because it doesn't run or is older than
// driver.QwenMinVersion, gets the reason instead, the one the station logs at its start and a service's log hides
// on macOS (Spanwire #101). It writes nothing, so it asks for no system settings.
func listAgents(name, cfgPath string, out io.Writer) error {
	cfg, err := loadInstance(cfgPath, name)
	if err != nil {
		return err
	}
	cfg, managedErr := withManaged(cfg, name)
	fmt.Fprintf(out, "claude-code\t%s\n", cfg.Claude)
	if q := cfg.QwenCode; q != nil {
		if _, err := station.OfferQwen(context.Background(), cfg, *q, "", run.Exec{}); err != nil {
			fmt.Fprintf(out, "qwen-code\tnot offered\t%s\n", strings.Join(strings.Fields(err.Error()), " "))
		} else {
			fmt.Fprintf(out, "qwen-code\t%s\t%s\t%s\n", q.Command, q.BaseURL, q.Model)
		}
	}
	if o := cfg.OpenCode; o != nil {
		images := ""
		if o.Images {
			images = "\timages"
		}
		webSearch := ""
		if o.WebSearch != "" {
			webSearch = "\tweb search " + o.WebSearch
		}
		fmt.Fprintf(out, "opencode\t%s\t%s\t%s\t%s%s%s\n", o.Command, o.BaseURL, o.Model, strings.Join(o.AllowCommands, ", "), images, webSearch)
	}
	return managedErr
}

// confirmAgentWith asks as folder add does: on macOS the system's dialog only, elsewhere the controlling terminal.
func confirmAgentWith(name, what string) error {
	if runtime.GOOS == "darwin" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		ok, err := approval.DeviceOwner{}.Approve(ctx, approval.Request{Kind: approval.Agent, Text: what, Station: name})
		switch {
		case err != nil:
			return fmt.Errorf("not set up: %w", err)
		case !ok:
			return errors.New("not set up: refused in the dialog")
		}
		return nil
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return errors.New("not set up: there is no terminal to confirm on; run station agent in a terminal on this machine")
	}
	defer tty.Close()
	fmt.Fprintf(tty, "Sessions started through Spanwire may then run %s. Set it up? [y/N] ", what)
	line, _ := bufio.NewReader(tty).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return errors.New("not set up")
}
