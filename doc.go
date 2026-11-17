// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

/*
Package edds implements Arma/DayZ EDDS (Enfusion DDS) container read/write
with optional LZ4 chunk-stream compression.

Current EDDS stores a DDS header followed by a block table
and bodies per mipmap level (smallest to largest).
Blocks may be uncompressed (COPY) or LZ4 compressed
using Enfusion chunk-stream format with a rolling 64KB dictionary.

[Read] and [Decode] return the largest mip as NRGBA.
[ReadConfig] reports its dimensions and NRGBA color model from the DDS headers.

Package-level [Read] and [Write] helpers operate on file paths.
[Decode] and [Encode] operate on io.Reader and io.Writer streams.
[EncodeFromBlocks] writes pre-encoded mipmap payloads
to an io.Writer without re-encoding image pixels.

Image-based encoding requires a non-nil image with valid pixels throughout its bounds.
For slice-backed images, the stride and pixel storage must cover those bounds.
A nil image interface returns [ErrNilImage].

Encoder and Decoder reuse internal buffers for batch pipelines.
They are not safe for concurrent use; create one per worker goroutine.
Images returned by Decoder share its reusable pixel buffer
and are valid only until the next [Decoder.Decode] call on the same Decoder.
*/
package edds
