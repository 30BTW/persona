import{resolve}from"node:path";import{nativeAuthError}from"./errors.js";import{API_KEY_METHOD,geminiKeyMode}from"./provider.js";const NATIVE_UNSET=["GEMINI_API_KEY","GOOGLE_GEMINI_BASE_URL","PERSONA_AGY_MODEL_PROVIDER"];function channelKey(spec){return`${spec.id}\0${spec.authMode}\0${spec.rev}`}function normalizeChannel(raw,fallbackEnv,agyDir){if(raw&&typeof raw=="object"){const env=raw.env&&typeof raw.env=="object"?{...raw.env}:null,id=typeof raw.id=="string"&&raw.id.trim()?raw.id.trim():"native",hasKey=!!(env&&String(env.GEMINI_API_KEY||"").trim()),authRaw=(typeof raw.auth_mode=="string"?raw.auth_mode:typeof raw.authMode=="string"?raw.authMode:"").trim().toLowerCase(),keyMode=authRaw?authRaw===API_KEY_METHOD||authRaw==="gemini":hasKey,spec={id,authMode:keyMode?API_KEY_METHOD:"oauth",rev:typeof raw.rev=="string"?raw.rev.trim():"",env,keyMode};return spec.key=channelKey(spec),spec}const keyMode=geminiKeyMode({env:fallbackEnv,agyDir}),spec={id:"native",authMode:keyMode?API_KEY_METHOD:"oauth",rev:"",env:null,keyMode};return spec.key=channelKey(spec),spec}class AgyAcpPool {
  constructor({ defaultSpec, defaultCwd, make }) {
    this.defaultSpec = defaultSpec
    this.defaultCwd = defaultCwd || process.cwd()
    this.make = make
    this.binaryGen = 0
    this.authGen = 0
    this.pools = new Map
    this.latestByChannel = new Map
    this.sessionPools = new Map
    this.defaultKey = this.keyFor(defaultSpec, this.defaultCwd)
    this.defaultAcp = make(defaultSpec, this.defaultKey, this.binaryGen, this.authGen)
    this.pools.set(this.defaultKey, this.defaultAcp)
    this.latestByChannel.set(defaultSpec.id, defaultSpec.key)
  }
  keyFor(spec, cwd, gen = this.binaryGen, authGen = this.authGen) {
    const s = spec || this.defaultSpec
    const authPart = isNativeOAuthChannel(s) && authGen > 0 ? `\0a${authGen}` : ''
    return `${s.key}\0${resolve(cwd || this.defaultCwd)}\0g${gen}${authPart}`
  }
  rekeyAuth(key, authGen = this.authGen) {
    const base = String(key).replace(/\0a\d+$/, '')
    return authGen > 0 ? `${base}\0a${authGen}` : base
  }
  bumpBinaryGeneration() {
    this.binaryGen++
    this.defaultKey = this.keyFor(this.defaultSpec, this.defaultCwd)
    this.defaultAcp = this.make(this.defaultSpec, this.defaultKey, this.binaryGen, this.authGen)
    this.pools.set(this.defaultKey, this.defaultAcp)
    return this.binaryGen
  }
  bumpAuthGeneration(shouldKeep = () => false) {
    this.authGen++
    const moves = []
    for (const [oldKey, acp] of [...this.pools.entries()]) {
      if (!isNativeOAuthChannel(acp?.channelSpec) || !shouldKeep(acp)) continue
      const newKey = this.rekeyAuth(oldKey, this.authGen)
      if (newKey && newKey !== oldKey) moves.push({ oldKey, newKey, acp })
    }
    for (const { oldKey, newKey, acp } of moves) {
      if (this.pools.has(newKey)) continue
      if (this.pools.get(oldKey) === acp) this.pools.delete(oldKey)
      acp.authGen = this.authGen
      acp.poolKey = newKey
      this.pools.set(newKey, acp)
      for (const [rawId, k] of this.sessionPools) {
        if (k === oldKey) this.sessionPools.set(rawId, newKey)
      }
    }
    if (isNativeOAuthChannel(this.defaultSpec)) {
      this.defaultKey = this.keyFor(this.defaultSpec, this.defaultCwd)
      const kept = this.pools.get(this.defaultKey)
      if (kept) {
        this.defaultAcp = kept
      } else {
        this.defaultAcp = this.make(this.defaultSpec, this.defaultKey, this.binaryGen, this.authGen)
        this.pools.set(this.defaultKey, this.defaultAcp)
      }
    }
    return this.authGen
  }
  get(spec, cwd, opts) {
    const s = spec || this.defaultSpec, key = this.keyFor(s, cwd)
    let acp = this.pools.get(key)
    if (!acp) {
      acp = this.make(s, key, this.binaryGen, this.authGen)
      this.pools.set(key, acp)
    }
    if (s.id !== 'native' && (opts?.markLatest !== false || !this.latestByChannel.has(s.id))) this.latestByChannel.set(s.id, s.key)
    return acp
  }
  bindSession(rawId, spec, cwd) {
    if (rawId && spec) this.sessionPools.set(rawId, this.keyFor(spec, cwd))
  }
  poolKeyOf(rawId) {
    return this.sessionPools.get(rawId) || this.defaultKey
  }
  forSession(rawId) {
    const key = this.sessionPools.get(rawId)
    return key && this.pools.get(key) || this.defaultAcp
  }
  isAuthSuperseded(acp) {
    return !!(isNativeOAuthChannel(acp?.channelSpec) && typeof acp?.authGen === 'number' && acp.authGen !== this.authGen)
  }
  isSuperseded(key, acp) {
    if (typeof acp?.binaryGen === 'number' && acp.binaryGen !== this.binaryGen) return true
    if (this.isAuthSuperseded(acp)) return true
    const spec = acp?.channelSpec, id = spec?.id
    return !!(id && id !== 'native' && this.latestByChannel.get(id) && this.latestByChannel.get(id) !== spec.key)
  }
  hasActiveExtra() {
    for (const [key, acp] of this.pools) {
      if (key !== this.defaultKey && (acp.proc || acp.recycling || this.isSuperseded(key, acp))) return true
    }
    return false
  }
  entries() { return this.pools.entries() }
  values() { return this.pools.values() }
  delete(key, acp) {
    if (this.pools.get(key) === acp) this.pools.delete(key)
    for (const [rawId, k] of this.sessionPools) if (k === key) this.sessionPools.delete(rawId)
  }
}class NativeOAuthRecovery{constructor({timeoutMs=15e3,cooldownMs=6e4,now=Date.now}={}){this.timeoutMs=timeoutMs,this.cooldownMs=cooldownMs,this.now=now,this.generation=0,this.retryAt=0,this.flight=null,this.paused=!1,this.pauseReason=""}fail(reason,log){// #21466: a failed interactive oauth-personal attempt (timeout/failed) means the provider cannot refresh
// quietly right now (offline/proxy down/expired token). Re-opening the interactive sign-in on every cooldown
// opens a browser tab per minute for hours. Pause automatic recovery for this outage until explicit evidence
// (a completed prompt on the pool or a new CLI sign-in stamp) calls resume().
this.paused=!0,this.pauseReason=reason,this.retryAt=this.now()+this.cooldownMs,log(JSON.stringify({event:"agy_native_auth_refresh",outcome:reason,paused:!0,cooldownMs:this.cooldownMs}));return nativeAuthError(reason)}resume(reason){if(!this.paused)return!1;this.paused=!1,this.pauseReason="",this.retryAt=0;return!0}async refresh(generation,authenticate,log){while(this.flight){const p=this.flight;try{return await p}catch(error){if(error?.authRecovery!=="connection_changed")throw error;if(this.flight===p)this.flight=null}}if(this.paused)throw log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"paused",reason:this.pauseReason})),nativeAuthError("paused");if(this.now()<this.retryAt)throw log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"cooldown"})),nativeAuthError("cooldown");if(generation!==this.generation)return;const f=(async()=>{log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"started",timeoutMs:this.timeoutMs}));try{await authenticate(this.timeoutMs),this.generation++,this.retryAt=0,this.paused=!1,this.pauseReason="",log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"succeeded"}))}catch(error){if(error?.authRecovery==="connection_changed"){log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"connection_changed"}));throw error}throw this.fail(error?.acpTimeout?"timeout":"failed",log)}})();this.flight=f;try{return await f}finally{if(this.flight===f)this.flight=null}}}function isNativeOAuthChannel(spec){return spec?.id==="native"&&spec.authMode==="oauth"&&!spec.keyMode&&!NATIVE_UNSET.some(k=>spec.env?.[k]!=null&&String(spec.env[k]).trim())}export{AgyAcpPool,NATIVE_UNSET,NativeOAuthRecovery,channelKey,isNativeOAuthChannel,normalizeChannel};
