// Pass only WebRTC negotiation fields. In particular, do not advertise
// support for tunneling media to older clients or forward media packets.
export function signalingData(data) {
  if (!data || typeof data !== "object" || data.packet != null || data.relay || data.requestRelay) return null;
  const d = data.description;
  if (d && (d.type === "offer" || d.type === "answer") &&
      typeof d.sdp === "string" && d.sdp.startsWith("v=0\r\n") && !data.candidate) {
    return { description: { type: d.type, sdp: d.sdp } };
  }
  // Compatibility with clients that still trickle one candidate at a time.
  const c = data.candidate;
  if (c && !d && typeof c.candidate === "string" && c.candidate.startsWith("candidate:") &&
      c.candidate.length <= 1024 && !/[\r\n]/.test(c.candidate)) {
    const candidate = { candidate: c.candidate };
    if (typeof c.sdpMid === "string" && c.sdpMid.length <= 64) candidate.sdpMid = c.sdpMid;
    if (Number.isInteger(c.sdpMLineIndex) && c.sdpMLineIndex >= 0 && c.sdpMLineIndex <= 65535) {
      candidate.sdpMLineIndex = c.sdpMLineIndex;
    }
    if (typeof c.usernameFragment === "string" && c.usernameFragment.length <= 256) {
      candidate.usernameFragment = c.usernameFragment;
    }
    return { candidate };
  }
  return null;
}
