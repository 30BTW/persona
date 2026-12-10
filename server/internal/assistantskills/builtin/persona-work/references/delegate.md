# Delegating within a space

For Agents that report only to this space, check the target computer's bindings, roles and presets with
`a2a_sessions(presets: true)`. Pass a matching role handle or preset in `tier` when available.

Dispatch with `a2a_send` using `machine_id` and the project's `cwd`, then check `a2a_get`. Respect requested models, effort,
speed and capability. Pass a requested model verbatim in `model`. If the computer cannot run it, fix the binding using
the options in the error and retry with the same model and scope.
