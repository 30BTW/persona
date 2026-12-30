---
name: persona-settings
description: Use when asked to find, read, change, copy, or reset any Persona setting.
---

# Persona settings

Read only the matching reference.

| Intent | Reference |
| --- | --- |
| General, Appearance, Notifications, Shortcuts | [Preferences](references/preferences.md) |
| Assistant, Memory, Knowledge, Automation, Permissions, capability checks | [Intelligence](references/intelligence.md) |
| Models, Agents, Integrations | [Capabilities](references/capabilities.md) |
| Modules, Devices, Hub, Labs | [System](references/system.md) |
| Copy between assistants, device preference, Web UI recovery, or key reset | [Assistants and devices](references/multi-assistant-and-device.md) |

Call `persona_settings` on demand (use tool search if folded).
Start with `action=list` (narrow `query`, optional `category`); try alternate keywords before assuming a key is absent, then `action=get` the exact `key`.
Verify chat role/scope and live values before claiming a capability is missing or inactive; state unreadable fields plainly.
Change only requested keys with listed actions/values. Use `action=batch` with `changes` (omit single-item fields) for one confirmation, including `tasks.trust`.

Never ask for passwords, keys, or tokens in chat.
Outward, credential, irreversible, and reset edits need phone confirmation (`autonomous` audits cardless non-sensitive edits, never credentials or `autonomous` escalation).
Wait for the result before reporting a change.
