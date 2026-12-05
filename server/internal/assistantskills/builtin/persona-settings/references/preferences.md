# Preferences

| Setting | Where to look |
| --- | --- |
| General | Language, translation, start page, and chat flow. Search for the requested preference by name and use General in Settings for controls absent from the catalog. |
| Appearance | Theme, text size, colors, and layout. Open Appearance on the device the user wants to change. |
| Notifications | Alerts, quiet hours, and message sources. The `notifications` catalog includes `notifications.low_distraction`. Use the device's Settings for its own alert controls. |
| Shortcuts | Keyboard bindings. Use Shortcuts in Settings on the device that will use the binding. |

For example, list with `{"action":"list","category":"notifications","query":"low_distraction"}` and read with `{"action":"get","key":"notifications.low_distraction"}`. After reading, use `set` with the key and its documented `value` for a requested change. Report the value after the tool confirms it. If the owner catalog is unavailable, say what you could read and leave unverified values alone.
