import { AfterViewInit, Component, ElementRef, ViewChild } from '@angular/core';
import { GameStateService } from 'src/app/services/game-state.service';
import { PlayerService } from 'src/app/services/player.service';
import { WebsocketService } from 'src/app/services/websocket.service';

@Component({
    selector: 'app-recv-ans',
    templateUrl: './recv-ans.component.html',
    styleUrls: ['./recv-ans.component.less']
})
export class RecvAnsComponent implements AfterViewInit {
    questionAnswer: string;
    @ViewChild('answerInput') private answerInput?: ElementRef<HTMLInputElement>;

    constructor(
        private websocket: WebsocketService,
        protected game: GameStateService,
        protected player: PlayerService,
    ) { }

    // Saves a tap: the player who buzzed can start typing at once
    ngAfterViewInit() {
        this.answerInput?.nativeElement.focus();
    }

    handleAnswer() {
        if (this.questionAnswer && this.player.CanAnswer()) {
            this.websocket.Send({
                state: this.game.State(),
                answer: this.questionAnswer,
            })
        }
        this.questionAnswer = '';
    }
}
