# edds

Minimal EDDS reader/writer for Arma/DayZ with LZ4 chunk-stream support.

[edds] reads and writes EDDS files (DDS header + block table + block bodies),
supports COPY/LZ4 blocks, and decodes the largest mipmap into NRGBA.

## Implemented

* EDDS read (config + decode largest mip)
* EDDS write (RGBA/BGRA and BC1/BC2/BC3, optional mipmaps)
* Stream-oriented encode/decode APIs for `io.Reader` / `io.Writer`
* Reusable `Encoder` / `Decoder` for batch pipelines
* Optional passthrough of `bcn.EncodeOptions` (quality/workers/etc.)
* LZ4 Enfusion chunk-stream compress/decompress (COPY/LZ4 blocks)
* DDS header interop via `github.com/woozymasta/bcn`

## Usage

### Read EDDS

```go
img, err := edds.Read("atlas.edds")
if err != nil {
  /* handle */
}
_ = img
```

### Read EDDS with limits

The decoder defaults allow up to 32 table entries
and 1 GiB each for a stored block, decoded mip payload, and NRGBA image.
The input budget is 2 GiB, capped below the platform's maximum native integer.
It applies to the whole file for `ReadWithOptions`,
and to bytes read or skipped from the starting position for `DecodeWithOptions`.
A 16K RGBA top mip fits the per-image limit.

Tighten these limits for untrusted input:

```go
img, err := edds.ReadWithOptions("atlas.edds", &edds.ReadOptions{
  MaxBlockBytes:   64 << 20,
  MaxDecodedBytes: 64 << 20,
  MaxImageBytes:   64 << 20,
  MaxInputBytes:   128 << 20,
})
_ = img
_ = err
```

### Read config only

```go
cfg, err := edds.ReadConfig("atlas.edds")
if err != nil {
  /* handle */
}
_ = cfg
```

`ReadConfig` validates the DDS headers
and reports dimensions and `color.NRGBAModel`.
Decode limits and mip bodies are checked when reading the image.

### Write EDDS with mipmaps (BGRA8)

```go
err := edds.WriteWithMipmaps(img, "atlas.edds", 0) // 0 = full chain
if err != nil {
  /* handle */
}
```

`MaxMipMaps: 0` writes every level down to 1×1
(for example, 16K produces 15 levels).

### Write EDDS with format

```go
err := edds.WriteWithFormat(img, "atlas_bc5.edds", bcn.FormatBC5, 0)
if err != nil {
  /* handle */
}
```

### Write EDDS with full options

```go
err := edds.WriteWithOptions(img, "atlas_dxt5.edds", &edds.WriteOptions{
  Format:     bcn.FormatDXT5,
  MaxMipMaps: 0,
  Compression: edds.CompressionOptions{
    Mode: edds.CompressionLZ4,
  },
  EncodeOptions: &bcn.EncodeOptions{
    QualityLevel: 8,
    Workers: 0,
  },
})
if err != nil {
  /* handle */
}
```

Use `CompressionNone` for COPY blocks
or `CompressionLZ4HC` with `HCLevel` for slower size-priority compression.

### Write EDDS from pre-encoded blocks

```go
err := edds.WriteFromBlocks("atlas_bc3.edds", bcn.FormatDXT5, width, height, mipPayloads)
if err != nil {
  /* handle */
}
```

### Stream encode/decode

```go
var buf bytes.Buffer

if err := edds.Encode(&buf, img); err != nil {
  /* handle */
}

decoded, err := edds.Decode(bytes.NewReader(buf.Bytes()))
if err != nil {
  /* handle */
}
_ = decoded
```

Pre-encoded mip payloads can be written to any `io.Writer`:

```go
err := edds.EncodeFromBlocks(&buf, bcn.FormatDXT5, width, height, mipPayloads)
if err != nil {
  /* handle */
}
```

An I/O error during stream encoding can leave a partial EDDS in the writer.

### Batch encode/decode

Use one `Encoder` or `Decoder` per worker goroutine to reuse internal buffers:

```go
enc := edds.NewEncoder()
dec := edds.NewDecoder()

_ = enc.Encode(w, img)
decoded, err := dec.Decode(r)
_ = decoded
_ = err
```

`Encoder` and `Decoder` are not safe for concurrent use.
Images returned by `Decoder` share its reusable pixel buffer
and remain valid only until the next decode call on the same decoder.
Copy the image if it must be retained.

Reusable instances can retain large buffers from earlier textures
while processing smaller ones.
To make these buffers eligible for garbage collection,
drop references to the old instance.
Images returned by a decoder can keep its pixel buffer alive,
so drop those references as well.
Use a fresh instance to continue processing.

## Notes

* Writing supports `BGRA8`, `RGBA8`,
  and `BC1` through `BC5`, with unsigned `BC4` and `BC5`.
  The DDS FourCC codes for `BC1`, `BC2`, and `BC3` are
  `DXT1`, `DXT3`, and `DXT5`, respectively.
  `WriteOptions.SwizzleProfile` can apply known Workbench channel transforms
  before encoding; EDDS does not store the selected profile.
* Read-only formats include `DXT2` and `DXT4`,
  signed `BC4` and `BC5`, `BC7`, `BGRX8`, `R8`, `RG8`, `RGB10A2`,
  `R8S`, `RG8S`, `A8`, `RGB565`, `RGBA5551`, and `RGBA4444`.
* Decoding converts `DXT2`, `DXT4`, and DX10 textures marked as
  premultiplied to straight alpha.
* Legacy files without a block table carry a single mip.
  The reader consumes the body through EOF and accepts a raw mip
  of the exact size or an LZ4 chunk stream with an optional raw-size prefix.
  Raw pixel rows must be tightly packed in a supported layout.
  A leading `COPY` marker or `LZ4`
  followed by an ASCII space selects the table parser.
* `BC2` (`DXT3`), `BC4`, and `BC5` may decode in tooling
  but may not display correctly in-game/Workbench.
* EDDS input maps to a single 2D texture.

## Disclaimer

This is an independent project and is not affiliated with,
endorsed by, or authorized by Bohemia Interactive a.s.

All referenced trademarks and product names belong to their respective owners
and are used solely for identification and compatibility purposes.

[edds]: https://pkg.go.dev/github.com/woozymasta/edds
