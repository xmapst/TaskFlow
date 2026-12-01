const inputChunkBytes = 32 * 1024

export function* terminalInputChunks(data: Uint8Array<ArrayBuffer>, utf8: boolean) {
  for (let offset = 0; offset < data.length;) {
    let end = Math.min(offset + inputChunkBytes, data.length)
    if (utf8 && end < data.length) {
      while (end > offset && (data[end]! & 0xc0) === 0x80) end--
      if (end === offset) end = offset + inputChunkBytes
    }
    yield data.subarray(offset, end)
    offset = end
  }
}
