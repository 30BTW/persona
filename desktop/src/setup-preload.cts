import { contextBridge, ipcRenderer } from "electron";
import type { LinkCommand } from "./link-contract.cjs";

const setup = Object.freeze({
  saveHub(address: string) { return ipcRenderer.invoke("desktop:hub-set", address); },
  getHub() { return ipcRenderer.invoke("desktop:hub-get"); },
  openExternal(url: string) { return ipcRenderer.invoke("desktop:open-external", url); },
  linkStatus() { return ipcRenderer.invoke("desktop:link-status"); },
  linkCommand(command: LinkCommand) { return ipcRenderer.invoke("desktop:link-command", command); },
  setShortcut(key: string, enabled: boolean) { return ipcRenderer.invoke("desktop:setup-shortcut-set", key, enabled); },
  getLaunchAtLogin() { return ipcRenderer.invoke("desktop:setup-login-get"); },
  setLaunchAtLogin(enabled: boolean) { return ipcRenderer.invoke("desktop:setup-login-set", enabled); },
  takePairingLink() { return ipcRenderer.invoke("desktop:setup-pair-link-take"); },
  onPairingLink(callback: () => void) { ipcRenderer.on("desktop:setup-pair-link", () => callback()); },
  getConnection() { return ipcRenderer.invoke("desktop:connection-get"); },
  testConnection() { return ipcRenderer.invoke("desktop:connection-test"); },
  editConnection(edit: { readonly action: string; readonly url: string; readonly pin?: string }) { return ipcRenderer.invoke("desktop:connection-edit", edit); },
  onConnectionChange(callback: () => void) { ipcRenderer.on("desktop:connection-changed", () => callback()); },
});
contextBridge.exposeInMainWorld("desktopSetup", setup);
