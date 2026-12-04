# Persona Browser Extension

Manifest V3 browser extension for Chrome, Edge, and other Chromium browsers. Select text on any webpage, write a short comment, and send it straight to your Persona main conversation without leaving the page.

See [`docs/web/browser-extension.md`](../docs/web/browser-extension.md) for architecture, pairing, and security details.

## Load unpacked in Chrome / Chromium

1. Open `chrome://extensions`.
2. Enable **Developer mode**.
3. Click **Load unpacked** and select this `browser-extension/` directory.
4. Click the Persona toolbar icon, enter your Persona address (for example `https://persona.example.com`), and pair using Browser QR Sign-in from your phone.

## Run tests

```sh
node --test browser-extension/test/*.test.mjs
```
