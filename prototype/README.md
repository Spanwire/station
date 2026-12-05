# Prototype: driven sessions over stream-json (don't merge)

Throwaway experiments for [Spanwire/spanwire#222](https://github.com/Spanwire/spanwire/issues/222), run against Claude Code 2.1.337 on 2026-12-05. The findings are in the issue; this folder keeps the scripts that produced them.

Each script starts `claude -p --input-format stream-json --output-format stream-json --verbose` (through `drive.py`), logs every line both ways with a timestamp, and plays one scenario. Run one with `python3 -I prototype/<script>.py <scratch dir> <log file>` from a scratch directory, never a real repository.

| Script                                | Question                                                                             |
| ------------------------------------- | ------------------------------------------------------------------------------------ |
| `q1_midturn.py`                       | A message written while a turn runs a tool                                           |
| `q1b_notool.py`                       | A message written while a turn only streams text, and one written while idle         |
| `q2_permissions.py`                   | Permission prompts: `allow`, `deny`, `never` (plus `--permission-prompt-tool stdio`) |
| `q2_init.py`                          | Whether the SDK `initialize` handshake alone routes prompts to the host              |
| `q2c_message_while_pending.py`        | A message written while a permission prompt waits                                    |
| `q3_question.py`                      | AskUserQuestion                                                                      |
| `q4_restart.py`                       | Kill mid-turn (`KILL` or `TERM`), then `--resume` in stream-json mode                |
| `q5_acp.py`, `q5b_acp_permissions.py` | The same through `@agentclientprotocol/claude-agent-acp` 0.115.0                     |
| `q6_visibility.py`                    | `claude agents --json`, and Remote Control via the `remote_control` control request  |

The logs are not committed: they hold the machine's hook output and plugin context.
