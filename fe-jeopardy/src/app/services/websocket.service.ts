import { Injectable } from '@angular/core';
import { ReconnectingSocket } from './reconnecting-socket';

/** The game socket. Connect with `play/<game name>`. */
@Injectable({
	providedIn: 'root'
})
export class WebsocketService extends ReconnectingSocket { }
