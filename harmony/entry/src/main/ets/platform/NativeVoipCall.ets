import { common } from '@kit.AbilityKit';
import { avSession } from '@kit.AVSessionKit';
import { voipCall } from '@kit.CallServiceKit';
import { image } from '@kit.ImageKit';

export interface NativeVoipCallCallbacks {
  onAnswer: (callId: string) => void;
  onReject: (callId: string) => void;
  onHangUp: (callId: string) => void;
  onMuteChanged: (callId: string, muted: boolean) => void;
  onSpeakerChanged: (callId: string, speakerOn: boolean) => void;
}

export interface NativeVoipRingResult {
  readonly systemCallUiShown: boolean;
  readonly avSessionActive: boolean;
  readonly superseded?: boolean;
}

export type NativeVoipCallStateKind = 'ringing' | 'answered' | 'active' | 'holding' | 'disconnected';

/**
 * Guarded HarmonyOS native VoIP Call & AVSession (`voice_call`) bridge for Urgent Calls,
 * Weekly Review Calls, and persistent in-app Voice Calls.
 *
 * Uses `@kit.CallServiceKit` (`voipCall`) + `@kit.AVSessionKit` (`avSession`, type `'voice_call'`),
 * with strict `canIUse` + `try/catch` guards so emulators and headless tests cleanly fall back
 * to the in-app `UrgentCallScreen` overlay without throwing.
 */
export class NativeVoipCallBridge {
  private callbacks: NativeVoipCallCallbacks | undefined = undefined;
  private uiEventHandler: ((info: voipCall.VoipCallUiEventInfo) => void) | undefined = undefined;
  private activeVoipCallId: string = '';
  private currentCallId: string = '';
  private currentMuted: boolean = false;
  private currentAvState: NativeVoipCallStateKind = 'disconnected';
  private session: avSession.AVSession | undefined = undefined;
  private pendingSessionCreate: Promise<avSession.AVSession | undefined> | undefined = undefined;
  private avatarMap: image.PixelMap | undefined = undefined;
  private callEpoch: number = 0;
  private sessionEpoch: number = 0;
  private avatarEpoch: number = 0;
  private pendingAvatarCreate: Promise<image.PixelMap | undefined> | undefined = undefined;
  private metaSeq: number = 0;
  private stateSeq: number = 0;
  private audioSeq: number = 0;
  private currentSpeaker: boolean | undefined = undefined;
  // System disconnects outlive their owner and its write queues.
  private pendingRetirements: Set<Promise<boolean>> = new Set<Promise<boolean>>();
  private systemWrites: Promise<boolean> = Promise.resolve(false);
  private avWrites: Promise<void> = Promise.resolve();
  private activation: Promise<boolean> = Promise.resolve(false);

  private hasVoipCallCapability(): boolean {
    try {
      return typeof canIUse === 'function' && canIUse('SystemCapability.Telephony.VoipCallManager');
    } catch (_) {
      return false;
    }
  }

  private hasAvSessionCapability(): boolean {
    try {
      return typeof canIUse === 'function' && canIUse('SystemCapability.Multimedia.AVSession.Core');
    } catch (_) {
      return false;
    }
  }

  setCallbacks(callbacks: NativeVoipCallCallbacks | undefined): void {
    this.callbacks = callbacks;
  }

  isMuted(): boolean {
    return this.currentMuted;
  }

  activeSessionCallId(): string {
    return this.currentCallId || this.activeVoipCallId;
  }

  handleAvToggleMute(): boolean {
    const id = this.activeSessionCallId();
    if (!id) return false;
    this.reportAudioEvent(id, !this.currentMuted).catch(() => {});
    this.callbacks?.onMuteChanged(id, this.currentMuted);
    return this.currentMuted;
  }

  private ensureUiEventListener(): boolean {
    const epoch = this.callEpoch;
    const listener = (info: voipCall.VoipCallUiEventInfo): void => {
      if (epoch === this.callEpoch && this.uiEventHandler) this.handleUiEvent(info);
    };
    try {
      voipCall.on('voipCallUiEvent', listener);
      this.uiEventHandler = listener;
      return true;
    } catch (_) {
      return false;
    }
  }

  private detachUiEventListener(): void {
    const listener = this.uiEventHandler;
    this.uiEventHandler = undefined;
    if (listener) {
      try { voipCall.off('voipCallUiEvent', listener); } catch (_) {}
    }
  }

  private handleUiEvent(info: voipCall.VoipCallUiEventInfo): void {
    const cb = this.callbacks;
    if (!info || !info.callId || info.callId !== this.currentCallId) return;
    const id = info.callId;
    switch (info.voipCallUiEvent) {
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_VOICE_ANSWER:
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_VIDEO_ANSWER:
        cb?.onAnswer(id);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_REJECT:
        cb?.onReject(id);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_HANGUP:
        cb?.onHangUp(id);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_MUTED:
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_UNMUTED:
        this.audioSeq++;
        this.currentMuted = info.voipCallUiEvent === voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_MUTED;
        this.updateAvCallState().catch(() => {});
        cb?.onMuteChanged(id, this.currentMuted);
        break;
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_SPEAKER_ON:
      case voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_SPEAKER_OFF:
        this.audioSeq++;
        this.currentSpeaker = info.voipCallUiEvent === voipCall.VoipCallUiEvent.VOIP_CALL_EVENT_SPEAKER_ON;
        cb?.onSpeakerChanged(id, this.currentSpeaker);
        break;
      default:
        break;
    }
  }

  private async ensureAvatarPixelMap(): Promise<image.PixelMap | undefined> {
    if (this.avatarMap) return this.avatarMap;
    if (!this.pendingAvatarCreate) this.pendingAvatarCreate = this.createAvatarPixelMap(this.avatarEpoch);
    const pending = this.pendingAvatarCreate;
    try {
      return await pending;
    } finally {
      if (this.pendingAvatarCreate === pending) this.pendingAvatarCreate = undefined;
    }
  }

  private async createAvatarPixelMap(epoch: number): Promise<image.PixelMap | undefined> {
    try {
      const side = 16;
      const bytes = new Uint8Array(side * side * 4);
      for (let i = 0; i < side * side; i++) {
        bytes[i * 4] = 0x1e;
        bytes[i * 4 + 1] = 0x6b;
        bytes[i * 4 + 2] = 0xf2;
        bytes[i * 4 + 3] = 0xff;
      }
      const pm = await image.createPixelMap(bytes.buffer, {
        size: { width: side, height: side },
        pixelFormat: image.PixelMapFormat.RGBA_8888,
        editable: true
      });
      if (this.avatarEpoch !== epoch) {
        try { await pm.release(); } catch (_) {}
        return undefined;
      }
      this.avatarMap = pm;
      return pm;
    } catch (_) {
      return undefined;
    }
  }

  async reportIncomingCall(
    context: common.Context | undefined,
    callId: string,
    callerName: string,
    abilityName: string = 'EntryAbility'
  ): Promise<NativeVoipRingResult> {
    const cleanId = (callId || '').trim();
    const cleanName = (callerName || 'Persona').trim().slice(0, 64) || 'Persona';
    const cancelled: NativeVoipRingResult = { systemCallUiShown: false, avSessionActive: false, superseded: true };
    if (!cleanId) return cancelled;
    const hadOwner = !!this.currentCallId;
    const previous = this.retireCall();
    const epoch = this.callEpoch;
    const sessionEpoch = this.sessionEpoch;
    const meta = ++this.metaSeq;
    const state = this.stateSeq;
    const audio = this.audioSeq;
    this.currentCallId = cleanId;
    this.currentAvState = 'ringing';
    if (hadOwner) await previous;
    if (epoch !== this.callEpoch) return cancelled;

    if (this.hasVoipCallCapability()) {
      try {
        const avatar = await this.ensureAvatarPixelMap();
        while (this.pendingRetirements.size > 0 && epoch === this.callEpoch) {
          await Promise.all(Array.from(this.pendingRetirements));
        }
        if (epoch !== this.callEpoch || sessionEpoch !== this.sessionEpoch || this.currentCallId !== cleanId) {
          return cancelled;
        }
        if (avatar && this.ensureUiEventListener()) {
          const attr: voipCall.VoipCallAttribute = {
            callId: cleanId,
            voipCallType: voipCall.VoipCallType.VOIP_CALL_VOICE,
            userName: cleanName,
            userProfile: avatar,
            abilityName: abilityName,
            voipCallState: voipCall.VoipCallState.VOIP_CALL_STATE_RINGING,
            showBannerForIncomingCall: true,
            isConferenceCall: false,
            isVoiceAnswerSupported: true
          };
          const reason = await voipCall.reportIncomingCall(attr);
          if (epoch !== this.callEpoch) {
            if (reason === voipCall.ErrorReason.ERROR_NONE && this.currentCallId !== cleanId) {
              await this.trackRetirement(this.disconnectVoip(cleanId));
            }
            return cancelled;
          }
          if (reason === voipCall.ErrorReason.ERROR_NONE) {
            this.activeVoipCallId = cleanId;
            // Registration starts in ringing state. Replay only changes made while it was pending.
            if (this.stateSeq !== state) this.writeSystemState();
            if (this.audioSeq !== audio) this.writeSystemAudio(this.currentSpeaker);
            await this.systemWrites;
          }
        }
      } catch (_) {
        // Keep the in-app session available if CallServiceKit declines registration.
      }
    }

    if (epoch !== this.callEpoch) return cancelled;
    if (!this.activeVoipCallId) this.detachUiEventListener();
    const active = await this.activateCurrentSession(context, cleanName, meta);
    if (epoch !== this.callEpoch) return cancelled;
    return { systemCallUiShown: this.activeVoipCallId === cleanId, avSessionActive: active };
  }

  async reportCallStateChange(callId: string, state: NativeVoipCallStateKind): Promise<boolean> {
    const id = (callId || '').trim() || this.activeSessionCallId();
    if (!id || id !== this.currentCallId) return false;
    if (state === 'disconnected') return this.retireCall();

    this.currentAvState = state;
    this.stateSeq++;
    const system = this.writeSystemState();
    await this.updateAvCallState();
    return system;
  }

  private writeSystemState(): Promise<boolean> {
    const id = this.activeVoipCallId;
    if (!id) return Promise.resolve(false);
    const epoch = this.callEpoch;
    const seq = this.stateSeq;
    this.systemWrites = this.systemWrites.then(async (): Promise<boolean> => {
      if (epoch !== this.callEpoch || seq !== this.stateSeq) return false;
      const state = this.currentAvState;
      const mapped = state === 'ringing'
        ? voipCall.VoipCallState.VOIP_CALL_STATE_RINGING
        : state === 'answered'
          ? voipCall.VoipCallState.VOIP_CALL_STATE_ANSWERED
          : state === 'active'
            ? voipCall.VoipCallState.VOIP_CALL_STATE_ACTIVE
            : voipCall.VoipCallState.VOIP_CALL_STATE_HOLDING;
      try {
        await voipCall.reportCallStateChange(id, mapped);
        return epoch === this.callEpoch && seq === this.stateSeq;
      } catch (_) {
        return false;
      }
    });
    return this.systemWrites;
  }

  async reportAudioEvent(callId: string, muted: boolean, speakerOn?: boolean): Promise<void> {
    const id = (callId || '').trim() || this.activeSessionCallId();
    if (!id || id !== this.currentCallId) return;
    this.currentMuted = muted;
    if (speakerOn !== undefined) this.currentSpeaker = speakerOn;
    this.audioSeq++;
    const system = this.writeSystemAudio(speakerOn);
    await this.updateAvCallState();
    await system;
  }

  private writeSystemAudio(speakerOn?: boolean): Promise<boolean> {
    const id = this.activeVoipCallId;
    if (!id) return Promise.resolve(false);
    const epoch = this.callEpoch;
    const seq = this.audioSeq;
    const current = (): boolean => epoch === this.callEpoch && seq === this.audioSeq;
    this.systemWrites = this.systemWrites.then(async (): Promise<boolean> => {
      if (!current()) return false;
      try {
        await voipCall.reportCallAudioEventChange(
          id,
          this.currentMuted ? voipCall.CallAudioEvent.AUDIO_EVENT_MUTED : voipCall.CallAudioEvent.AUDIO_EVENT_UNMUTED
        );
        if (speakerOn !== undefined && current()) {
          await voipCall.reportCallAudioEventChange(
            id,
            speakerOn ? voipCall.CallAudioEvent.AUDIO_EVENT_SPEAKER_ON : voipCall.CallAudioEvent.AUDIO_EVENT_SPEAKER_OFF
          );
        }
        return current();
      } catch (_) {
        return false;
      }
    });
    return this.systemWrites;
  }

  private bindSessionHandlers(created: avSession.AVSession): void {
    const id = this.currentCallId;
    const epoch = this.sessionEpoch;
    const current = (): boolean => this.session === created && this.sessionEpoch === epoch && this.currentCallId === id;
    try {
      created.on('answer', () => {
        if (current()) this.callbacks?.onAnswer(id);
      });
    } catch (_) {}
    try {
      created.on('hangUp', () => {
        if (current()) this.callbacks?.onHangUp(id);
      });
    } catch (_) {}
    try {
      created.on('toggleCallMute', () => {
        if (current()) this.handleAvToggleMute();
      });
    } catch (_) {}
  }

  private async destroySession(s: avSession.AVSession): Promise<void> {
    try { await s.setAVCallState({ state: avSession.CallState.CALL_STATE_IDLE, muted: false }); } catch (_) {}
    try { await s.deactivate(); } catch (_) {}
    try { await s.destroy(); } catch (_) {}
  }

  private async ensureVoiceCallSession(
    context: common.Context,
    expectedEpoch: number
  ): Promise<avSession.AVSession | undefined> {
    if (this.session) return this.session;
    if (!this.pendingSessionCreate) {
      this.pendingSessionCreate = (async (): Promise<avSession.AVSession | undefined> => {
        try {
          const created = await avSession.createAVSession(context, 'PersonaVoiceCall', 'voice_call');
          if (this.sessionEpoch !== expectedEpoch) {
            await this.destroySession(created);
            return undefined;
          }
          if (this.session) {
            await this.destroySession(created);
            return this.session;
          }
          this.session = created;
          this.bindSessionHandlers(created);
          return created;
        } catch (_) {
          return undefined;
        }
      })();
    }
    const createPromise = this.pendingSessionCreate;
    try {
      const resolved = await createPromise;
      if (this.sessionEpoch !== expectedEpoch || !resolved || this.session !== resolved) {
        return undefined;
      }
      return resolved;
    } finally {
      if (this.pendingSessionCreate === createPromise) {
        this.pendingSessionCreate = undefined;
      }
    }
  }

  async activateVoiceCallSession(
    context: common.Context | undefined,
    callerName: string,
    mode: 'incoming' | 'active' = 'active',
    muted: boolean = false,
    callId: string = ''
  ): Promise<boolean> {
    const id = (callId || '').trim() || this.currentCallId || 'voice-call';
    if (id !== this.currentCallId) {
      this.retireCall().catch(() => {});
      this.currentCallId = id;
    }
    const state: NativeVoipCallStateKind = mode === 'incoming' ? 'ringing' : 'active';
    if (this.currentAvState !== state) {
      this.currentAvState = state;
      this.stateSeq++;
      this.writeSystemState();
    }
    if (this.currentMuted !== muted) {
      this.currentMuted = muted;
      this.audioSeq++;
      this.writeSystemAudio();
    }
    return this.activateCurrentSession(context, callerName, ++this.metaSeq);
  }

  private async activateCurrentSession(
    context: common.Context | undefined,
    callerName: string,
    meta: number
  ): Promise<boolean> {
    if (meta !== this.metaSeq) return this.activation;
    if (!context || !this.hasAvSessionCapability()) return false;
    const epoch = this.sessionEpoch;
    const session = this.ensureVoiceCallSession(context, epoch);
    // Start creation immediately to share it, but serialize metadata and activation.
    this.activation = this.activation.then(async (): Promise<boolean> => {
      const s = await session;
      if (!s || epoch !== this.sessionEpoch || meta !== this.metaSeq) return false;
      const metadata: avSession.CallMetadata = { name: (callerName || 'Persona').trim() || 'Persona' };
      try { await s.setCallMetadata(metadata); } catch (_) {}
      if (epoch !== this.sessionEpoch || meta !== this.metaSeq) return false;
      await this.updateAvCallState();
      if (epoch !== this.sessionEpoch || meta !== this.metaSeq) return false;
      try {
        await s.activate();
        return epoch === this.sessionEpoch;
      } catch (_) {
        return false;
      }
    });
    const active = await this.activation;
    if (epoch !== this.sessionEpoch) return false;
    if (meta !== this.metaSeq) return this.activation;
    return active;
  }

  private updateAvCallState(): Promise<void> {
    const s = this.session;
    if (!s) return Promise.resolve();
    const epoch = this.sessionEpoch;
    this.avWrites = this.avWrites.then(async (): Promise<void> => {
      if (epoch !== this.sessionEpoch || this.session !== s) return;
      const state = this.currentAvState;
      const avState = state === 'ringing'
        ? avSession.CallState.CALL_STATE_INCOMING
        : state === 'holding'
          ? avSession.CallState.CALL_STATE_HOLDING
          : avSession.CallState.CALL_STATE_ACTIVE;
      try { await s.setAVCallState({ state: avState, muted: this.currentMuted }); } catch (_) {}
    });
    return this.avWrites;
  }

  private async trackRetirement(pending: Promise<boolean>): Promise<boolean> {
    this.pendingRetirements.add(pending);
    try {
      return await pending;
    } finally {
      this.pendingRetirements.delete(pending);
    }
  }

  private async disconnectVoip(id: string): Promise<boolean> {
    // CallServiceKit accepts only an ID. Never disconnect its newly registered owner.
    if (this.activeVoipCallId === id) return false;
    try {
      await voipCall.reportCallStateChange(id, voipCall.VoipCallState.VOIP_CALL_STATE_DISCONNECTED);
      return true;
    } catch (_) {
      return false;
    }
  }

  private async retireCall(): Promise<boolean> {
    // Revoke ownership before the first await. Only captured resources may be torn down.
    this.callEpoch++;
    this.sessionEpoch++;
    const id = this.activeVoipCallId;
    const session = this.session;
    const system = this.systemWrites;
    const av = this.avWrites;
    const activation = this.activation;
    this.activeVoipCallId = '';
    this.currentCallId = '';
    this.currentMuted = false;
    this.currentSpeaker = undefined;
    this.currentAvState = 'disconnected';
    this.session = undefined;
    this.pendingSessionCreate = undefined;
    this.systemWrites = Promise.resolve(false);
    this.avWrites = Promise.resolve();
    this.activation = Promise.resolve(false);
    this.detachUiEventListener();
    const disconnected = id
      ? this.trackRetirement(system.then(() => this.disconnectVoip(id)))
      : Promise.resolve(false);
    if (session) {
      await activation;
      await av;
      await this.destroySession(session);
    }
    return disconnected;
  }

  async deactivateVoiceCallSession(callId: string = ''): Promise<void> {
    if (callId && this.currentCallId !== callId) return;
    await this.retireCall();
  }

  async cleanup(): Promise<void> {
    this.avatarEpoch++;
    this.pendingAvatarCreate = undefined;
    const pm = this.avatarMap;
    this.avatarMap = undefined;
    await this.retireCall();
    if (pm) {
      try { await pm.release(); } catch (_) {}
    }
  }
}

export const nativeVoipCall: NativeVoipCallBridge = new NativeVoipCallBridge();
