import { DurableObject } from "cloudflare:workers";
import { signalingData } from "./signaling.js";

const reject = status => new Response(null, { status });

export default {
  fetch(request, env) {
    const path = new URL(request.url).pathname;
    if (path === "/health") return Response.json({ ok: true });
    if (!/^\/v1\/rooms\/[A-Z2-7]{12}$/.test(path)) return reject(404);
    if (request.method !== "GET" || request.headers.get("Upgrade")?.toLowerCase() !== "websocket") return reject(426);
    if (request.headers.has("Origin")) return reject(403);
    return env.ROOMS.getByName(path).fetch(request);
  },
};

// A room exists only while a socket is connected. The attachment survives
// hibernation, so no in-memory roster or database cleanup is needed.
export class Room extends DurableObject {
  members() {
    return this.ctx.getWebSockets().filter(ws => ws.readyState === WebSocket.OPEN);
  }

  fetch(request) {
    const headers = request.headers;
    let name;
    try {
      name = decodeURIComponent((headers.get("X-GoMeet-Name") || "").replaceAll("+", " ")).trim();
    } catch {
      return reject(400);
    }
    if (!name || [...name].length > 24 || /[\p{Cc}\p{Cf}]/u.test(name)) return reject(400);
    const mode = headers.get("X-GoMeet-Mode");
    const others = this.members();
    if (mode !== "create" && mode !== "join") return reject(400);
    if (mode === "join" && !others.length) return reject(404);
    if (mode === "create" && others.length) return reject(409);
    if (others.length >= 6) return reject(429);

    const [client, socket] = Object.values(new WebSocketPair());
    const member = { id: crypto.randomUUID(), name, muted: true };
    this.ctx.acceptWebSocket(socket);
    socket.serializeAttachment(member);
    socket.send(JSON.stringify({
      type: "welcome", member, peers: others.map(ws => ws.deserializeAttachment()),
    }));
    this.broadcast(socket, { type: "join", member });
    return new Response(null, { status: 101, webSocket: client });
  }

  broadcast(sender, message) {
    const json = JSON.stringify(message);
    for (const ws of this.members()) {
      if (ws !== sender) ws.send(json);
    }
  }

  webSocketMessage(ws, raw) {
    if (typeof raw !== "string" || raw.length > 32768) return ws.close(1009, "Invalid frame");
    let msg;
    try {
      msg = JSON.parse(raw);
    } catch {
      return ws.close(1007, "Invalid JSON");
    }
    const member = ws.deserializeAttachment();
    if (msg?.type === "mute" && typeof msg.muted === "boolean") {
      member.muted = msg.muted;
      ws.serializeAttachment(member);
      this.broadcast(ws, { type: "mute", from: member.id, muted: member.muted });
    } else if (msg?.type === "signal" && typeof msg.to === "string" && msg.to !== member.id) {
      // Always derive the sender from the socket, never from client input.
      const data = signalingData(msg.data);
      if (!data) return ws.close(1008, "Only SDP and ICE signals are allowed");
      const target = this.members().find(peer => peer.deserializeAttachment().id === msg.to);
      target?.send(JSON.stringify({ type: "signal", from: member.id, data }));
    } else {
      ws.close(1008, "Unknown message");
    }
  }

  webSocketClose(ws) {
    const member = ws.deserializeAttachment();
    if (member) this.broadcast(ws, { type: "leave", from: member.id });
  }

  webSocketError(ws) {
    this.webSocketClose(ws);
  }
}
