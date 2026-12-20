import { Component, HostBinding, Input } from '@angular/core';
import { Player } from 'src/app/model/model';
import { GameStateService } from 'src/app/services/game-state.service';

@Component({
	selector: 'app-player-podium',
	templateUrl: './player-podium.component.html',
	styleUrls: ['./player-podium.component.less']
})
export class PlayerPodiumComponent {
	@Input() player: Player;
	@Input() scoreChanges: any = {}
	protected imageError: boolean = false;

	constructor(protected game: GameStateService) { }

	// Lets the mobile layout ring the chip of whoever has to act now
	@HostBinding('class.on-clock') get isOnClock(): boolean {
		return !!this.player && !this.game.BoardIntro() && !this.game.IsPaused() && this.onClock(this.player)
	}

	abs(num: number): number {
		if (!num) {
			return 0
		}
		return Math.abs(num)
	}

	scoreChange(): number {
		return this.scoreChanges[this.player.id] ?? 0
	}

	onClock(player: Player): boolean {
		return player.canPick || player.canAnswer || player.canWager
	}

	onImageError(): void {
		this.imageError = true;
	}
}
