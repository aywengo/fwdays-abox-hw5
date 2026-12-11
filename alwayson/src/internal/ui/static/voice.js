// Voice over WebSocket to /api/voice. The browser never talks to Gemini
// directly and never sees the API key.
//   mic -> AudioWorklet (16 kHz PCM16) -> binary frames -> server -> Live API
//   Live API audio (24 kHz PCM16) -> binary frames -> scheduled playback
export class Voice {
  constructor(handlers) {
    this.h = handlers;
    this.playAt = 0;
    this.sources = new Set();
  }

  async start() {
    this.stream = await navigator.mediaDevices.getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true } });
    this.ctx = new AudioContext();
    await this.ctx.audioWorklet.addModule('pcm-worklet.js');
    const proto = location.protocol === 'https:' ? 'wss' : 'ws';
    this.ws = new WebSocket(`${proto}://${location.host}/api/voice`);
    this.ws.binaryType = 'arraybuffer';
    this.ws.onmessage = (ev) => this.onMessage(ev);
    this.ws.onclose = () => this.stop();
    this.ws.onerror = () => this.h.onError?.('connection error');
    await new Promise((resolve, reject) => {
      this.ws.onopen = resolve;
      setTimeout(() => reject(new Error('voice connection timed out')), 10000);
    });
    const src = this.ctx.createMediaStreamSource(this.stream);
    this.node = new AudioWorkletNode(this.ctx, 'pcm-capture', { processorOptions: { targetRate: 16000 } });
    this.node.port.onmessage = (ev) => {
      if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(ev.data);
    };
    src.connect(this.node);
  }

  onMessage(ev) {
    if (ev.data instanceof ArrayBuffer) { this.play(ev.data); return; }
    let m;
    try { m = JSON.parse(ev.data); } catch { return; }
    switch (m.type) {
      case 'ready': this.h.onReady?.(m.model); break;
      case 'transcript': this.h.onTranscript?.(m.role, m.text); break;
      case 'text': this.h.onTranscript?.('model', m.text); break;
      case 'tool': this.h.onTool?.(m.name); break;
      case 'interrupted': this.flush(); break;
      case 'turn_complete': this.h.onTurn?.(); break;
      case 'error': this.h.onError?.(m.text); break;
      default: break;
    }
  }

  // play schedules one chunk of 24 kHz little-endian PCM16 after the last.
  play(buf) {
    if (!this.ctx) return;
    const pcm = new Int16Array(buf);
    const audio = this.ctx.createBuffer(1, pcm.length, 24000);
    const ch = audio.getChannelData(0);
    for (let i = 0; i < pcm.length; i++) ch[i] = pcm[i] / 32768;
    const src = this.ctx.createBufferSource();
    src.buffer = audio;
    src.connect(this.ctx.destination);
    const now = this.ctx.currentTime;
    this.playAt = Math.max(this.playAt, now + 0.02);
    src.start(this.playAt);
    this.playAt += audio.duration;
    this.sources.add(src);
    src.onended = () => this.sources.delete(src);
  }

  // flush stops queued playback when the user barges in.
  flush() {
    for (const s of this.sources) { try { s.stop(); } catch { /* already stopped */ } }
    this.sources.clear();
    this.playAt = 0;
  }

  stop() {
    if (this.stopped) return;
    this.stopped = true;
    try { if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify({ type: 'end' })); } catch { /* closing */ }
    this.ws?.close();
    this.flush();
    this.node?.disconnect();
    this.stream?.getTracks().forEach((t) => t.stop());
    this.ctx?.close();
    this.h.onClose?.();
  }
}
