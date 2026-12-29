import { test } from "node:test";
import assert from "node:assert/strict";
import { signalingData } from "./src/signaling.js";

test("strip relay capabilities from transitional client descriptions", () => {
  for (const type of ["offer", "answer"]) {
    const description = { type, sdp: "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" };
    assert.deepEqual(signalingData({ description, canRelay: true, preferRelay: true }), { description });
    assert.equal(signalingData({ description, relay: true }), null);
  }
});

test("keep trickled ICE candidates, discard unrelated fields", () => {
  const candidate = { candidate: "candidate:1 1 udp 123 192.0.2.1 4321 typ host", sdpMLineIndex: 0, sdpMid: "0" };
  assert.deepEqual(signalingData({ candidate: { ...candidate, packet: "unused" } }), { candidate });
});

test("reject packets, relay requests and malformed signals", () => {
  for (const data of [{ packet: "YWJj" }, { requestRelay: true }, { relay: true, packet: "AA==" },
    { description: { type: "offer", sdp: "invalid" } }, { candidate: { candidate: "invalid" } }, {}, null]) {
    assert.equal(signalingData(data), null);
  }
});
