package driver

import (
	"context"
	"os"
	"path/filepath"

	"github.com/Spanwire/station/station/internal/agent"
)

// openCodeHowTo tells the agent how to work without waiting for its person (#176), and where: in its session's folder,
// where it clones the repository it works on (#228, ADR 0063). It allows nothing: the rules are openCodeConfig's, and
// an agent that doesn't know them asks for harmless commands, only because of how it wrote them.
const openCodeHowTo = `# Running commands on this station

Your person answers every command that asks for permission, and until then your work stands still. Ordinary commands
(git, gh, the project's tests, linters and builds) run without asking when they are written like this:

- One command per call: no &&, ||, ;, pipes, redirects, $(...), variables or line breaks. Long output is cut for you.
- Choose the folder with the shell tool's workdir, not with cd, git -C or a full path in the command.
- Call programs by their name, not by their path, and name files relative to the workdir.
- Create and change files with the edit tools, not with the shell.
- Write a long text, such as a pull request's, into a file inside the project and pass the file (--body-file). Never commit it.
- Open a pull request as a draft (gh pr create --draft), and push your own branch by its name.

# Where to work

Work only in the folder your session started in, and in folders inside it. A command or a file anywhere else asks.

- When the repository you are to work on isn't in that folder yet, clone it there: with that folder as the workdir,
  git clone https://<host>/<owner>/<name> (its https address and nothing else: no folder name, no options, no quotes;
  not gh repo clone). Never clone into a temporary folder or anywhere else.
- Then use the clone as the workdir, and install its dependencies there yourself (npm ci for a project with a
  package-lock.json). Nothing is installed for you.
`

// howToPath is the file OpenCode reads openCodeHowTo from: its configuration takes instructions as files only.
func (o OpenCode) howToPath() string {
	return filepath.Join(o.DataDir, "opencode", "how-to-work.md")
}

// writeHowTo writes the file when it isn't there or says something else. Without it a session only asks more often, so
// a failure doesn't keep one from starting.
func (o OpenCode) writeHowTo() {
	if have, err := os.ReadFile(o.howToPath()); err == nil && string(have) == openCodeHowTo {
		return
	}
	_ = agent.WriteFile(o.howToPath(), []byte(openCodeHowTo), 0o600)
}

// startEnv is the environment of a session that starts or resumes now, with the file its configuration names in place;
// task: it is a task's, in a folder of its own.
func (o OpenCode) startEnv(ctx context.Context, task bool) []string {
	o.writeHowTo()
	o.task = task
	return openCodeEnv(o.withContext(ctx))
}
