import { Injectable } from '@angular/core';
import { ReconnectingSocket } from './reconnecting-socket';

@Injectable({
	providedIn: 'root'
})
export class ReactionsService extends ReconnectingSocket {
	override Connect(path = 'reactions'): void {
		super.Connect(path)
	}
}
