import { Component, Input } from '@angular/core';
import { Observer } from 'rxjs';
import { environment } from '../../../environments/environment';
import { ServerUnavailableMsg } from '../../model/model';
import { ApiService } from '../../services/api.service';
import { GameStateService } from '../../services/game-state.service';
import { ModalService } from '../../services/modal.service';

@Component({
	selector: 'app-pre-game',
	templateUrl: './pre-game.component.html',
	styleUrls: ['./pre-game.component.less']
})
export class PreGameComponent {
	@Input() gameName: string;
	protected gameLink: string;
	protected linkCopied: boolean = false;
	private copiedTimeout: any;

	constructor(
		protected game: GameStateService,
		private api: ApiService,
		private modal: ModalService
	) {
		this.gameLink = environment.gameLink
	}

	openJoinLink(): void {
		window.open('join/' + this.game.Name(), '_blank')
	}

	// Full URL with the scheme, so texting apps turn it into a tappable link
	joinUrl(): string {
		let base = this.gameLink.startsWith('http') ? this.gameLink : `${window.location.protocol}//${this.gameLink}`
		return `${base}/join/${this.game.Name()}`
	}

	// Opens the phone's share sheet (Messages, WhatsApp, group chats...).
	// Where there is none, as on most desktops, the link is copied instead.
	invite(): void {
		let url = this.joinUrl()
		if (navigator.share) {
			navigator.share({
				title: 'T-Rex Trivia',
				text: `Join my T-Rex Trivia game! Code: ${this.game.Code()}`,
				url: url,
			}).catch(() => { })
			return
		}
		this.copyJoinLink()
	}

	copyJoinLink(): void {
		navigator.clipboard.writeText(this.joinUrl()).then(() => {
			this.linkCopied = true
			clearTimeout(this.copiedTimeout)
			this.copiedTimeout = setTimeout(() => this.linkCopied = false, 2000)
		}, () => { })
	}

	addBot(): void {
		this.api.AddBot().subscribe(this.handleResp())
	}

	startGame(): void {
		this.api.StartGame().subscribe(this.handleResp())
	}

	private handleResp(): Partial<Observer<any>> {
		return {
			next: () => { },
			error: (err: any) => {
				let msg = err.status != 0 ? err.error.message : ServerUnavailableMsg;
				this.modal.displayMessage(msg)
			}
		}
	}
}
