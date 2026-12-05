# Harness selection

Source: `docs/specs/harness.md` (implemented project UI).

## Purpose

The Harness section on a project page. The owner picks which of the operator's declared kagent Harnesses the project's workspaces run on, or none, which means the provider's default workspace. A change applies to workspaces created afterwards only.

## Tokens

- Section `border-border`, padding `p-md`, gap `gap-md`, radius `rounded-none`.
- Heading `text-title font-semibold`. Current line, label and controls `text-body`. Hint `text-muted-foreground`.
- Save error `text-destructive`.
- Select `border-border bg-background`. Save is the primary button.

## States

- **loading:** "Loading the Harness…" as a status line. No controls yet.
- **read failed:** an error block titled "Could not load the Harness." with "Try again".
- **contract break:** "Mainloop sent a Harness that does not match the contract." Nothing is shown as if it were valid.
- **current:** "Current: <name>", or "Current: None: the provider’s default workspace".
- **select:** "None: the provider’s default workspace" first, then the declared names in the operator's order. A saved name the operator no longer declares stays in the list as "<name> (no longer declared)".
- **save:** enabled only when the choice differs from the saved one. While saving it reads "Saving…" and is disabled.
- **saved:** the current line and the select show the server's answer.
- **save refused:** the server's reason, then "The Harness was not changed." The owner's choice stays in the select.

## Keyboard and screen reader

- The select has the accessible name "Harness" and is described by the hint "Only workspaces created afterwards use it; running ones keep theirs."
- A refused save is a single alert.

## Touch

- The select and Save are at least 44 px tall.

## Behaviour that must hold

- Reads never change the Harness.
- None is sent as `null`, never as an empty name.
- The server's refusal reason is shown, never replaced with a generic message.
- The section never says a running workspace moved to the new Harness.

## Do

- Say in one line that only new workspaces use a change.

## Don't

- Don't hide a saved name the operator no longer declares.
- Don't use palette colours or hex values. Tokens only.
