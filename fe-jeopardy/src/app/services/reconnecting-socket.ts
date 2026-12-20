import { environment } from 'src/environments/environment';

// How long the page can be in the background before its socket is assumed dead.
// Phones often leave a socket looking open after switching apps when the server
// has long since dropped it, so after this long we reconnect regardless.
const STALE_AFTER_HIDDEN_MS = 15_000
const MAX_RETRY_DELAY_MS = 10_000

/**
 * A WebSocket that reconnects by itself: when the connection drops, when the
 * page comes back from the background, and when the device comes back online.
 * The open handler runs on every (re)connect, so it should send whatever the
 * server needs to identify the player. Close() stops it for good.
 */
export class ReconnectingSocket {
	private ws: WebSocket | null = null
	private path = ''
	private active = false
	private retries = 0
	private retryTimer: any = null
	private hiddenAt = 0
	private openHandler: () => void = () => { }
	private messageHandler: (event: { data: string }) => void = () => { }
	private statusHandler: (connected: boolean) => void = () => { }

	constructor() {
		document.addEventListener('visibilitychange', () => this.onVisibilityChange())
		window.addEventListener('online', () => this.reconnectNow())
	}

	Connect(path: string): void {
		this.Close()
		this.path = path
		this.active = true
		this.retries = 0
		this.open()
	}

	/** Stops reconnecting and closes the socket, e.g. when leaving the game */
	Close(): void {
		this.active = false
		clearTimeout(this.retryTimer)
		if (this.ws) {
			this.detach(this.ws)
			this.ws.close()
			this.ws = null
		}
	}

	OnOpen(callback: () => void): void {
		this.openHandler = callback
	}

	OnMessage(callback: (event: { data: string }) => void): void {
		this.messageHandler = callback
	}

	/** Called with false when the connection drops and true when it is back */
	OnStatus(callback: (connected: boolean) => void): void {
		this.statusHandler = callback
	}

	Send(data: any): void {
		if (this.ws?.readyState === WebSocket.OPEN) {
			this.ws.send(JSON.stringify(data))
		}
	}

	private open(): void {
		const ws = new WebSocket(`${environment.websocketProtocol}://${environment.apiServerUrl}/jeopardy/${this.path}`)
		this.ws = ws
		ws.onopen = () => {
			this.retries = 0
			this.statusHandler(true)
			this.openHandler()
		}
		ws.onmessage = (event) => this.messageHandler(event)
		ws.onclose = () => {
			if (this.ws !== ws || !this.active) {
				return
			}
			this.statusHandler(false)
			this.scheduleRetry()
		}
	}

	private scheduleRetry(): void {
		clearTimeout(this.retryTimer)
		const delay = Math.min(1000 * 2 ** this.retries, MAX_RETRY_DELAY_MS)
		this.retries++
		this.retryTimer = setTimeout(() => {
			if (this.active) {
				this.open()
			}
		}, delay)
	}

	private reconnectNow(): void {
		if (!this.active) {
			return
		}
		clearTimeout(this.retryTimer)
		if (this.ws) {
			this.detach(this.ws)
			this.ws.close()
		}
		this.retries = 0
		this.statusHandler(false)
		this.open()
	}

	private onVisibilityChange(): void {
		if (document.visibilityState === 'hidden') {
			this.hiddenAt = Date.now()
			return
		}
		if (!this.active) {
			return
		}
		const open = this.ws?.readyState === WebSocket.OPEN
		const hiddenLong = this.hiddenAt > 0 && Date.now() - this.hiddenAt > STALE_AFTER_HIDDEN_MS
		this.hiddenAt = 0
		if (!open || hiddenLong) {
			this.reconnectNow()
		}
	}

	private detach(ws: WebSocket): void {
		ws.onopen = null
		ws.onmessage = null
		ws.onclose = null
	}
}
