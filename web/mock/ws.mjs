// Just enough WebSocket (RFC 6455) for the terminal echo: no extensions, no fragmentation.
import { createHash } from "node:crypto";

export function accept(req, socket) {
  const key = req.headers["sec-websocket-key"];
  if (!key) return false;
  const hash = createHash("sha1")
    .update(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")
    .digest("base64");
  socket.write(
    `HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${hash}\r\n\r\n`,
  );
  return true;
}

export function frame(opcode, payload) {
  const len = payload.length;
  let head;
  if (len < 126) head = Buffer.from([0x80 | opcode, len]);
  else if (len < 65536) head = Buffer.from([0x80 | opcode, 126, len >> 8, len & 255]);
  else {
    head = Buffer.alloc(10);
    head[0] = 0x80 | opcode;
    head[1] = 127;
    head.writeBigUInt64BE(BigInt(len), 2);
  }
  return Buffer.concat([head, payload]);
}

export function wrap(socket, { onText, onBinary, onClose }) {
  let buf = Buffer.alloc(0);
  let closed = false;
  const api = {
    sendText: (s) => socket.writable && socket.write(frame(1, Buffer.from(s))),
    sendBinary: (b) => socket.writable && socket.write(frame(2, Buffer.from(b))),
    close: (code = 1000) => {
      if (closed) return;
      closed = true;
      if (socket.writable) socket.end(frame(8, Buffer.from([code >> 8, code & 255])));
    },
  };
  socket.on("data", (d) => {
    buf = Buffer.concat([buf, d]);
    for (;;) {
      if (buf.length < 2) return;
      const opcode = buf[0] & 15;
      const masked = (buf[1] & 128) !== 0;
      let len = buf[1] & 127;
      let off = 2;
      if (len === 126) {
        if (buf.length < 4) return;
        len = buf.readUInt16BE(2);
        off = 4;
      } else if (len === 127) {
        if (buf.length < 10) return;
        len = Number(buf.readBigUInt64BE(2));
        off = 10;
      }
      const need = off + (masked ? 4 : 0) + len;
      if (buf.length < need) return;
      const mask = masked ? buf.subarray(off, off + 4) : null;
      const payload = Buffer.from(buf.subarray(off + (masked ? 4 : 0), need));
      if (mask) for (let i = 0; i < payload.length; i++) payload[i] ^= mask[i % 4];
      buf = buf.subarray(need);
      if (opcode === 1) onText?.(payload.toString("utf8"));
      else if (opcode === 2) onBinary?.(payload);
      else if (opcode === 8) {
        api.close();
        onClose?.();
      } else if (opcode === 9 && socket.writable) socket.write(frame(10, payload));
    }
  });
  socket.on("close", () => {
    closed = true;
    onClose?.();
  });
  socket.on("error", () => {});
  return api;
}
