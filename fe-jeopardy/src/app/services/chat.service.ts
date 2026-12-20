import { Injectable } from '@angular/core';
import { ReconnectingSocket } from './reconnecting-socket';

@Injectable({
	providedIn: 'root'
})
export class ChatService extends ReconnectingSocket {
	override Connect(path = 'chat'): void {
		super.Connect(path)
	}
}
