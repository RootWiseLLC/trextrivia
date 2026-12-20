import { animate, state, style, transition, trigger } from '@angular/animations'
import { Component, ElementRef, OnDestroy, OnInit, ViewChild } from '@angular/core'
import { ActivatedRoute, Router } from '@angular/router'
import { Subscription } from 'rxjs'
import { GameState, Ping, Player, RoundState } from '../model/model'
import { GameStateService } from '../services/game-state.service'
import { JwtService } from '../services/jwt.service'
import { ModalService } from '../services/modal.service'
import { PlayerService } from '../services/player.service'
import { SoundService } from '../services/sound.service'
import { WebsocketService } from '../services/websocket.service'

const BadRequest = 4400
const Unauthorized = 4401
const ServerError = 4500

function isError(code: number): boolean {
	return code >= 4400
}

@Component({
	selector: 'app-game',
	templateUrl: './game.component.html',
	styleUrls: ['./game.component.less'],
	animations: [
		trigger('boardIntroFade', [
			state('void', style({ opacity: 0 })),
			transition('void => *', animate(2000)),
		]),
		trigger('pauseFade', [
			transition(':enter', [style({ opacity: 0 }), animate('150ms ease-out')]),
			transition(':leave', [animate('150ms ease-in', style({ opacity: 0 }))]),
		]),
		trigger('toastFade', [
			transition(':enter', [style({ opacity: 0, transform: 'translate(-50%, -10px)' }), animate('150ms ease-out')]),
			transition(':leave', [animate('200ms ease-in', style({ opacity: 0 }))]),
		]),
	]
})
export class GameComponent implements OnInit, OnDestroy {
	private countdownInterval: NodeJS.Timeout
	private previousState: GameState
	private previousRound: RoundState
	protected joinPath: string
	protected gameMessage: string
	protected questionAnswer: string
	protected wagerAmt: string
	protected scoreChanges: any = {}

	showPauseGame: boolean = false
	protected reconnecting = false
	private reconnectingTimer: any = null

	protected joinToast: string = ''
	private joinToastTimeout: NodeJS.Timeout

	// Pause screen. Times are measured on this device from when it first saw the
	// pause (or the resume), so a wrong clock on the phone doesn't skew them.
	protected pauseSecondsLeft: number = 0
	protected resumeCount: number = 0
	private pauseTick: NodeJS.Timeout | undefined
	private pauseSeenAt: number = 0
	private resumeSeenAt: number = 0
	private sawFirstMessage: boolean = false

	@ViewChild('jeopardyAudio') private jeopardyAudio: ElementRef
	protected showMusicInfo: boolean = false

	constructor(
		private websocket: WebsocketService,
		private jwt: JwtService,
		protected game: GameStateService,
		protected player: PlayerService,
		protected sound: SoundService,
		private modal: ModalService,
		private router: Router,
		private route: ActivatedRoute,
	) { }

	private soundSub: Subscription

	ngOnInit(): void {
		this.sound.inGame = true
		this.soundSub = this.sound.toggled.subscribe(() => this.onSoundToggled())
		this.route.paramMap.subscribe(params => {
			let gameName = params.get('gameName')
			this.joinPath = gameName ? `/join/${gameName}` : '/'
			this.websocket.Connect(`play/${gameName}`)
		})
		let showJeopardyMusicInfo = localStorage.getItem('showJeopardyMusicInfo')
		if (showJeopardyMusicInfo === null) {
			this.showMusicInfo = true
			setTimeout(() => {
				this.showMusicInfo = false
			}, 5000)
			localStorage.setItem('showJeopardyMusicInfo', 'shown')
		}

		let showPauseGame = localStorage.getItem('showPauseGame')
		if (showPauseGame === null) {
			this.showPauseGame = true
			setTimeout(() => {
				this.showPauseGame = false
			}, 5000)
			localStorage.setItem('showPauseGame', 'shown')
		}

		// The socket reconnects by itself after an app switch or a dropped
		// connection. Only say so if it takes more than a moment.
		this.websocket.OnStatus((connected: boolean) => {
			clearTimeout(this.reconnectingTimer)
			if (connected) {
				this.reconnecting = false
			} else {
				this.reconnectingTimer = setTimeout(() => this.reconnecting = true, 1500)
			}
		})

		this.websocket.OnOpen(() => {
			this.websocket.Send({
				state: GameState.PreGame,
				token: this.jwt.GetJWT(),
			})
		})

		this.websocket.OnMessage((event: { data: string }) => {
			let resp = JSON.parse(event.data)

			if (isError(resp.code)) {
				switch (resp.code) {
					case BadRequest:
					case Unauthorized:
						this.router.navigate([this.joinPath])
						break
					case ServerError:
						this.modal.displayMessage(resp.message)
						break
				}
				return
			}

			if (resp.message == Ping) {
				return
			}

			let savedPlayers = this.game.Players()
			let previousState = this.previousState
			let previousRound = this.previousRound

			this.game.updateGameState(resp.game)
			this.player.updatePlayer(resp.curPlayer)
			this.gameMessage = resp.message
			this.announceJoins(savedPlayers)
			this.updatePauseScreen()

			if (resp.code == 4100) {
				this.modal.displayMessage(resp.message)
				return
			}

			if (this.game.IsPaused()) {
				this.cancelCountdown()
				return
			}

			// Going back to RecvBuzz means the question is still live and the other
			// players can buzz on it, so the answer must stay hidden.
			const questionOver = this.game.State() !== GameState.RecvBuzz
			// A disconnect pauses the game into PreGame mid-question. The question
			// resumes afterwards, so that is not the end of it and gets no feedback.
			const paused = this.game.IsPaused()

			// Show answer feedback when transitioning from RecvAns to another state.
			// The round is checked as of the answer, not as of now - the last question
			// of a round lands us in Final Jeopardy, and testing the current round
			// there would swallow the feedback for the question just played.
			if (!paused &&
			    previousState === GameState.RecvAns &&
			    this.game.State() !== GameState.RecvAns &&
			    this.game.OfficialAnswer() !== '' &&
			    previousRound !== RoundState.FinalRound) {
				// Determine feedback type based on answer
				let feedbackType: 'correct' | 'incorrect' | 'timeout' = 'incorrect'
				const curAnswer = this.game.CurAnswer()
				// Check for timeout first (empty answer or explicit timeout marker)
				if (!curAnswer || curAnswer === '' || curAnswer === 'answer-timeout') {
					feedbackType = 'timeout'
				} else if (this.game.AnsCorrectness()) {
					feedbackType = 'correct'
				}

				this.modal.displayAnswerFeedback(feedbackType, questionOver, this.game.OfficialAnswer())
			}

			// Show timeout feedback when no one buzzes in (RecvBuzz timeout).
			// Leaving RecvBuzz for RecvAns just means someone buzzed in.
			if (!paused &&
			    previousState === GameState.RecvBuzz &&
			    this.game.State() !== GameState.RecvBuzz &&
			    this.game.State() !== GameState.RecvAns &&
			    this.game.OfficialAnswer() !== '' &&
			    previousRound !== RoundState.FinalRound) {
				this.modal.displayAnswerFeedback('timeout', questionOver, this.game.OfficialAnswer())
			}

			// Show Daily Double splash when transitioning to RecvWager (but not Final Jeopardy)
			if (this.game.State() === GameState.RecvWager &&
			    previousState !== GameState.RecvWager &&
			    !this.game.FinalRound()) {
				this.modal.displayAnswerFeedback('daily-double')
			}

			this.previousState = this.game.State()
			this.previousRound = this.game.Round()
			this.handleScoreChanges(savedPlayers)

			// Play the theme while a round's categories are revealed, and stop it
			// once the board intro hands over to the first pick.
			if (this.game.State() === GameState.BoardIntro && previousState !== GameState.BoardIntro) {
				this.startMusic()
			}
			if (previousState === GameState.BoardIntro && this.game.State() !== GameState.BoardIntro) {
				this.stopFinalJeopardyMusic()
			}

			// The think music plays while players write their Final answer.
			if (this.game.State() === GameState.RecvAns &&
			    this.game.FinalRound() &&
			    previousState !== GameState.RecvAns) {
				this.startFinalJeopardyMusic()
			}
			if (previousState === GameState.RecvAns &&
			    previousRound === RoundState.FinalRound &&
			    this.game.State() !== GameState.RecvAns) {
				this.stopFinalJeopardyMusic()
			}

			switch (this.game.State()) {
				case GameState.PreGame:
				case GameState.PostGame:
				case GameState.BoardIntro:
					this.cancelCountdown()
					break
				case GameState.RecvDispute:
					this.cancelCountdown()
					this.modal.displayDispute()
					break
				case GameState.RecvPick:
					this.startCountdownTimer(this.game.InRoundReview() ? this.game.RoundReviewTimeout() : this.game.PickTimeout())
					break
				case GameState.RecvBuzz:
					this.cancelCountdown()
					if (this.game.CurQuestionFirstBuzz()) {
						this.game.BlockBuzz(true)
						let buzzDelay = this.game.BuzzDelay()
						setTimeout(() => {
							this.game.BlockBuzz(false)
							this.startCountdownTimer(this.game.BuzzTimeout() - buzzDelay)
						}, buzzDelay * 1000)
					} else {
						this.startCountdownTimer(this.game.BuzzTimeout())
					}
					break
				case GameState.RecvAns:
					if (!this.game.FinalRound()) {
						this.startCountdownTimer(this.game.AnswerTimeout())
					} else if (this.game.StartFinalAnswerCountdown()) {
						this.startCountdownTimer(this.game.FinalAnswerTimeout())
					}
					break
				case GameState.RecvWager:
					if (!this.game.FinalRound()) {
						this.startCountdownTimer(this.game.WagerTimeout())
					} else if (this.game.StartFinalWagerCountdown()) {
						this.startCountdownTimer(this.game.FinalWagerTimeout())
					}
					break
				default:
					this.modal.displayMessage('Error while updating game')
					break
			}
		})
	}

	startCountdownTimer(seconds: number): void {
		this.cancelCountdown()
		if (this.game.IsPaused()) {
			return
		}
		let countdownBar = document.getElementById('countdown-bar')
		for (let i = 0; i < 2 * (seconds - 1); i++) {
			let countdownBox = document.createElement('div')
			countdownBox.id = `countdown-${i}`
			countdownBox.style.backgroundColor = 'red'
			countdownBar?.appendChild(countdownBox)
		}
		let start = 0
		let end = countdownBar!.children.length - 1
		this.countdownInterval = setInterval(() => {
			document.getElementById(`countdown-${start}`)!.style.backgroundColor = 'white'
			document.getElementById(`countdown-${end}`)!.style.backgroundColor = 'white'
			start += 1
			end -= 1
		}, 1000)
	}

	cancelCountdown(): void {
		clearInterval(this.countdownInterval)
		let countdownBar = document.getElementById('countdown-bar')
		while (countdownBar?.firstChild) {
			countdownBar.removeChild(countdownBar.firstChild)
		}
	}

	toggleSound(): void {
		this.sound.toggleSound()
	}

	// Runs for the toggle here and for the one in the phone header
	private onSoundToggled(): void {
		// Stop Final Jeopardy music if sound is disabled
		if (!this.sound.isSoundEnabled()) {
			this.jeopardyAudio.nativeElement.pause()
		} else if (this.game.State() === GameState.BoardIntro ||
		           (this.game.FinalRound() && this.game.State() === GameState.RecvAns)) {
			// Resume the music if sound was just enabled during the board intro or the Final answer
			this.jeopardyAudio.nativeElement.play()
		}

		// Dispatch custom event so board intro component can react to sound toggle
		window.dispatchEvent(new CustomEvent('soundToggle', { detail: { enabled: this.sound.isSoundEnabled() } }))
	}

	startFinalJeopardyMusic(): void {
		this.startMusic()
	}

	// Always starts from the top, since the same track also plays during board intros.
	private startMusic(): void {
		if (this.sound.isSoundEnabled()) {
			this.jeopardyAudio.nativeElement.currentTime = 0
			this.jeopardyAudio.nativeElement.play().catch(() => { })
		}
	}

	stopFinalJeopardyMusic(): void {
		this.jeopardyAudio.nativeElement.pause()
	}

	ngOnDestroy() {
		clearInterval(this.pauseTick)
		clearTimeout(this.joinToastTimeout)
		clearTimeout(this.reconnectingTimer)
		this.websocket.Close()
		this.soundSub?.unsubscribe()
		this.sound.inGame = false
	}

	pauseGame() {
		this.websocket.Send({ state: this.game.State(), pause: 1 })
	}

	resumeGame() {
		if (this.canResume()) {
			this.websocket.Send({ state: this.game.State(), pause: -1 })
		}
	}

	protected pausedByMe(): boolean {
		return this.game.PausedBy() === this.player.Id()
	}

	// The server enforces the same rule; this only decides what the screen offers
	protected canResume(): boolean {
		return !this.game.Resuming() &&
			(this.game.PausedBy() === '' || this.pausedByMe() || this.pauseSecondsLeft === 0)
	}

	private updatePauseScreen(): void {
		let firstMessage = !this.sawFirstMessage
		this.sawFirstMessage = true
		if (!this.game.ShowPauseScreen()) {
			if (this.pauseSeenAt !== 0) {
				this.leavePauseScreen()
			}
			return
		}
		let now = Date.now()
		let lockMs = this.game.PauseLock() * 1000
		if (this.pauseSeenAt === 0) {
			this.pauseSeenAt = now
			if (firstMessage) {
				// Joined mid-pause (e.g. after a refresh): trust the server's start time, within reason
				let serverStart = Date.parse(this.game.PausedAt())
				if (!isNaN(serverStart)) {
					this.pauseSeenAt = Math.min(now, Math.max(now - lockMs, serverStart))
				}
			}
			this.jeopardyAudio?.nativeElement.pause()
		}
		if (this.game.Resuming() && this.resumeSeenAt === 0) {
			this.resumeSeenAt = now
		} else if (!this.game.Resuming()) {
			this.resumeSeenAt = 0
		}
		this.tickPauseScreen()
		if (!this.pauseTick) {
			this.pauseTick = setInterval(() => this.tickPauseScreen(), 200)
		}
	}

	private tickPauseScreen(): void {
		let now = Date.now()
		let lockLeft = this.game.PauseLock() - (now - this.pauseSeenAt) / 1000
		this.pauseSecondsLeft = Math.max(0, Math.ceil(lockLeft))
		if (this.resumeSeenAt !== 0) {
			let countLeft = this.game.ResumeCountdown() - (now - this.resumeSeenAt) / 1000
			this.resumeCount = Math.max(1, Math.ceil(countLeft))
		}
	}

	private leavePauseScreen(): void {
		clearInterval(this.pauseTick)
		this.pauseTick = undefined
		this.pauseSeenAt = 0
		this.resumeSeenAt = 0
		// The Final Jeopardy think music was stopped by the pause
		if (this.game.FinalRound() && this.game.State() === GameState.RecvAns && this.sound.isSoundEnabled()) {
			this.jeopardyAudio.nativeElement.play().catch(() => { })
		}
	}

	// On the waiting screen, briefly names anyone (or any bot) who just joined.
	// The first state message carries everyone already there, so it announces no one.
	private announceJoins(savedPlayers: Player[]): void {
		if (!this.game.PreGame() || savedPlayers.length === 0) {
			return
		}
		let known = new Set(savedPlayers.map(p => p.id))
		let joined = this.game.Players()
			.filter(p => !known.has(p.id) && p.id !== this.player.Id())
			.map(p => p.name)
		if (joined.length === 0) {
			return
		}
		this.joinToast = `${joined.join(' and ')} joined`
		clearTimeout(this.joinToastTimeout)
		this.joinToastTimeout = setTimeout(() => this.joinToast = '', 2000)
	}

	handleScoreChanges(savedPlayers: Player[]): void {
		for (let i = 0; i < savedPlayers.length; i++) {
			let savedPlayer = savedPlayers[i]
			for (let j = 0; j < this.game.Players().length; j++) {
				let curPlayer = this.game.Players()[j]
				if (savedPlayer.id == curPlayer.id) {
					this.scoreChanges[curPlayer.id] = curPlayer.score - savedPlayer.score
				}
			}
		}

		setTimeout(() => {
			this.scoreChanges = {}
		}, 3000)
	}
}
