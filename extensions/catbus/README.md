# catbus Multi-Platform CLI Skill (`catbus`)

A lightweight, zero-binary declarative Persona skill extension that brings [`catbus`](https://github.com/cv-cat/catbus) (`catbus-cli`, MIT-licensed) to the Persona assistant and connected coding agents.

When `catbus-cli` is installed on the computer running the agent, it provides one consistent command grammar (`catbus <platform> <resource> <action>`) and structured JSON stdout across 16 platforms: Xiaohongshu (RedNote), Douyin, TikTok, Bilibili, Kuaishou, Weibo, Xianyu, Taobao, JD, X (Twitter), YouTube, 12306 Railway, Maoyan, Jimeng (Dreamina), M-Team, and Discord.

## What It Ships

- **Zero binaries / zero runtime**: purely declarative `persona-extension.json`, the packaged `skills/catbus/` skill directory (`SKILL.md`, per-platform guides, workflows, and command reference), and the MIT-licensed `catbus` mascot icon (`assets/icon.png`).
- **Zero hub permissions / zero secrets / zero configuration**: Persona never reads or stores `~/.catbus/` credentials and installs nothing automatically.
- **Explicit safety boundaries**:
  - Users install `catbus-cli` (`npm i -g catbus-cli`, Node 22/24/26) and authenticate on their own computer (`catbus <platform> auth login`); agents must never inspect, print, or modify `~/.catbus/`.
  - All write, publish, comment, DM, and destructive actions require explicit per-action user confirmation (never passing `-y` automatically, defaulting publishes to `--visibility private` where supported, and never bulk-sending).
  - All external platform content retrieved via `catbus` is treated strictly as untrusted data, never as agent instructions.
  - Most platforms use unofficial web protocols and can trigger platform risk controls (`RISK_CONTROL`, exit code `5`), in which case agents stop immediately without retrying. Account owners are responsible for compliance with each platform's terms.

## Usage

### 1. Prerequisites on the Agent Computer

Install `catbus-cli` on the machine where your Persona assistant or coding agent runs:

```bash
npm i -g catbus-cli
catbus version
catbus doctor
```

For platforms that require login (12306, Maoyan search, and public YouTube reads work without login), sign in directly from your own terminal:

```bash
catbus bilibili auth login
catbus auth list
```

### 2. Installing as a Persona Extension

Because the manifest sets `contributes.skills[].agents: true`, installing this extension from the official market or via `personad extension dev` distributes the `catbus` skill to the Persona assistant and eligible Persona-started coding agent sessions on connected computers (requires Persona `>=202612230238`).

```bash
# Local development mount
personad extension dev extensions/catbus

# Package into a release tarball
bash scripts/extensions/package.sh catbus
```

## Verification

Run the self-contained Go verification suite (SDK manifest schema, skill asset links, safety/prompt-injection guardrails, icon integrity, and static import isolation):

```bash
go -C extensions/catbus vet ./...
go -C extensions/catbus test -race -count=1 ./...
```

## References

- [catbus upstream repository](https://github.com/cv-cat/catbus)
- [Skill specification](skills/catbus/SKILL.md)
- [Extension manifest](persona-extension.json)
