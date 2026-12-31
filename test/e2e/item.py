"""Stream an item in the server's memory budget, including its CRC-32C."""
import hashlib
import json
import struct
import zlib


def entry(crc):
    for _ in range(8):
        crc = (crc >> 1) ^ (0x82F63B78 if crc & 1 else 0)
    return crc


TABLE = tuple(map(entry, range(256)))


def read_item(path, single):
    with path.open('rb') as f:
        header = f.readline()
        meta = json.loads(header)
        crc = 0xffffffff

        def update(chunk):
            nonlocal crc
            value = crc
            for byte in chunk:
                value = TABLE[(value ^ byte) & 255] ^ (value >> 8)
            crc = value

        update(header)
        raw = bytearray()
        digest = hashlib.sha256()
        files = path.name == 'files.item'
        manifest = None
        size = 0
        while True:
            word = f.read(4)
            if len(word) != 4:
                return 'missing end block'
            update(word)
            tag, = struct.unpack('>I', word)
            if tag == 0:
                break
            length = tag & 0x7fffffff
            if length > 262144:
                return 'oversized block'
            block = f.read(length)
            update(block)
            if tag >> 31:
                decoder = zlib.decompressobj(-15)
                block = decoder.decompress(block, 262145)
                if not decoder.eof or decoder.unused_data or len(block) > 262144:
                    return 'invalid Deflate block'
            if not files:
                raw.extend(block)
                continue
            if manifest is None:
                raw.extend(block)
                end = 4 + int.from_bytes(raw[:4], 'big')
                if len(raw) < end:
                    continue
                manifest = json.loads(raw[4:end])
                block = raw[end:]
                raw.clear()
            size += len(block)
            if meta['names'] == [single]:
                raw.extend(block)
            else:
                digest.update(block)
        if f.read() != struct.pack('>I', crc ^ 0xffffffff):
            return 'CRC-32C mismatch'
        if not files:
            return raw.decode()
        if len(manifest) != 1 or manifest[0].get('d') or manifest[0]['s'] != size or meta['raw_size'] != size:
            return 'unexpected file list or size'
        name = manifest[0]['p']
        return [name, raw.decode() if name == single else digest.hexdigest()]
