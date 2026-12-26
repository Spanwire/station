---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# A prompt may hold images

## Context and Problem Statement

A person wants to send an image with a prompt from a session's page (Spanwire/spanwire#299). The Agent Client Protocol (ACP) has image blocks for that, and an agent says in `initialize` whether it takes them (`promptCapabilities.image`). The station's filter (ADR 0012) let only text through and may be widened only with a decision: nothing Spanwire sends may name a program or a path. What of an image does the station pass on, how does Spanwire learn which session takes one, and how large may it be?

## Decision Outcome

- **The filter lets image blocks through, rebuilt.** Of an image block only `type`, `mimeType` and `data` reach the agent, `data` unchanged. The format must be `image/…` without parameters and the data base64. `uri`, `annotations` and `_meta` are left out: a `uri` could name a file or an address for the agent to read. Audio, links and embedded resources stay refused.
- **Per session.** A driven session in the snapshot says `promptCapabilities: { "image": true }` when its agent said so; otherwise the field is left out. The registry keeps it, so a stopped session and one taken over after a restart of the station say it too. An image for a session that doesn't take one is refused with "this session's agent takes no images", and a stopped session isn't resumed for it.
- **A model may take text only, whatever its agent says.** OpenCode says in `initialize` that it takes images, for every model. On a model server without image support one image, from the page or from OpenCode's read tool, then ended the session: it stays in the conversation, and every later request is refused (#155). So the station tells OpenCode that its model takes text only (`capabilities` in OpenCode's configuration), and OpenCode puts an error text in an image's place. The machine's owner says otherwise with `openCode.images` (`station agent opencode --images`, or the administrator's file); it is off by default, because a wrong "yes" costs the session and a wrong "no" only the image. An OpenCode session takes images only when OpenCode said so and the setting is on. When the station starts with it off, sessions from before are noted as taking none.
- **At most 5 MiB for a prompt**, its images included (`wire.MaxPromptBytes`, Spanwire ADR 0102). The text's 20,000 characters stay.
- **The echo is one message per block.** Spanwire sees each text and each image of a prompt as a `user_message_chunk` of its own with the prompt's id. An image is never cut, there or in the history: half an image is none.
- **The agent's transcript is the only place an image is kept.** `session/load` reads it from there (Claude Code, Qwen Code). It replays the newest 16 MiB of images; an older one is replayed as the text `[image]`, because Spanwire drops the oldest entries of a load over 32 MiB and images must not cost the conversation its text. In memory the station holds the prompt a process hasn't answered yet, to send it again, and at most 32 MiB of a session's last messages.
- The local door says `promptCapabilities.image` for the station as a whole, and each session's own in `_spanwire.app/sessions`.

No new protocol number: the field is optional, and a Spanwire that doesn't know it ignores it.

### Consequences

- Good, because any ACP client's image reaches any agent that takes images, in ACP's own format.
- Bad, because an image's `uri` is lost, which ACP allows as a hint of where it came from.
- Bad, because an OpenCode session has no history on the station (ADR 0036), so its images are gone from the page after a reload, as its text is.
