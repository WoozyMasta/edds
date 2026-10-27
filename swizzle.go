// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/edds

package edds

import (
	"fmt"
	"image"
)

const (
	// SwizzleProfileNone leaves channels unchanged.
	SwizzleProfileNone SwizzleProfile = iota
	// SwizzleProfileAlphaToRGB stores alpha in RGB and writes opaque alpha.
	SwizzleProfileAlphaToRGB
	// SwizzleProfileAmbientSpecularMapGA leaves RGBA channels unchanged.
	SwizzleProfileAmbientSpecularMapGA
	// SwizzleProfileNormalMapGA stores (0, G, 0, R).
	SwizzleProfileNormalMapGA
	// SwizzleProfileNormalMapNOHQ stores (0, G, 0, 1-R).
	SwizzleProfileNormalMapNOHQ
	// SwizzleProfileNormalSpecularMapXYZS leaves RGBA channels unchanged.
	SwizzleProfileNormalSpecularMapXYZS
	// SwizzleProfileSMDIToGS stores (B, G, 0, 1).
	SwizzleProfileSMDIToGS
	// SwizzleProfileTerrainLayerTexture leaves RGBA channels unchanged.
	SwizzleProfileTerrainLayerTexture
	// SwizzleProfileTerrainNormalSpecularSYxX stores (A, G, 0, R).
	SwizzleProfileTerrainNormalSpecularSYxX
	// SwizzleProfileTerrainSuperTexture leaves RGBA channels unchanged.
	SwizzleProfileTerrainSuperTexture
)

// SwizzleProfile selects a Workbench-compatible channel transform before encoding.
// Profiles transform pixel storage only; EDDS files do not record the selected profile.
// Workbench ColorNoise is omitted because it generates alpha noise rather than remapping channels.
type SwizzleProfile uint8

// String returns the Workbench profile name.
func (profile SwizzleProfile) String() string {
	switch profile {
	case SwizzleProfileNone:
		return "None"

	case SwizzleProfileAlphaToRGB:
		return "AlphaToRGB"

	case SwizzleProfileAmbientSpecularMapGA:
		return "AmbientSpecularMapGA"

	case SwizzleProfileNormalMapGA:
		return "NormalMapGA"

	case SwizzleProfileNormalMapNOHQ:
		return "NormalMap_NOHQ"

	case SwizzleProfileNormalSpecularMapXYZS:
		return "NormalSpecularMapXYZS"

	case SwizzleProfileSMDIToGS:
		return "SMDIToGS"

	case SwizzleProfileTerrainLayerTexture:
		return "TerrainLayerTexture"

	case SwizzleProfileTerrainNormalSpecularSYxX:
		return "TerrainNormalSpecular_SYxX"

	case SwizzleProfileTerrainSuperTexture:
		return "TerrainSuperTexture"

	default:
		return fmt.Sprintf("SwizzleProfile(%d)", profile)
	}
}

// isIdentity reports whether the profile preserves all four channels.
func (profile SwizzleProfile) isIdentity() bool {
	switch profile {
	case SwizzleProfileNone,
		SwizzleProfileAmbientSpecularMapGA,
		SwizzleProfileNormalSpecularMapXYZS,
		SwizzleProfileTerrainLayerTexture,
		SwizzleProfileTerrainSuperTexture:
		return true

	default:
		return false
	}
}

// validateSwizzleProfile reports whether profile is supported for writing.
func validateSwizzleProfile(profile SwizzleProfile) error {
	switch profile {
	case SwizzleProfileNone,
		SwizzleProfileAlphaToRGB,
		SwizzleProfileAmbientSpecularMapGA,
		SwizzleProfileNormalMapGA,
		SwizzleProfileNormalMapNOHQ,
		SwizzleProfileNormalSpecularMapXYZS,
		SwizzleProfileSMDIToGS,
		SwizzleProfileTerrainLayerTexture,
		SwizzleProfileTerrainNormalSpecularSYxX,
		SwizzleProfileTerrainSuperTexture:
		return nil

	default:
		return fmt.Errorf("%w: %d", ErrInvalidSwizzleProfile, profile)
	}
}

// applySwizzleProfileInto applies profile to src using dst when it has matching bounds.
func applySwizzleProfileInto(dst, src *image.NRGBA, profile SwizzleProfile) (*image.NRGBA, error) {
	if err := validateSwizzleProfile(profile); err != nil {
		return nil, err
	}

	if dst == nil || dst.Bounds() != src.Bounds() {
		dst = image.NewNRGBA(src.Bounds())
	}

	if src.Rect.Empty() {
		return dst, nil
	}

	rowBytes := 4 * src.Rect.Dx()
	for y := range src.Rect.Dy() {
		srcOffset := y * src.Stride
		dstOffset := y * dst.Stride
		srcRow := src.Pix[srcOffset : srcOffset+rowBytes]
		dstRow := dst.Pix[dstOffset : dstOffset+rowBytes]

		switch profile {
		case SwizzleProfileAlphaToRGB:
			for i := 0; i < rowBytes; i += 4 {
				a := srcRow[i+3]
				out := dstRow[i : i+4]
				out[0], out[1], out[2], out[3] = a, a, a, 255
			}

		case SwizzleProfileNormalMapGA:
			for i := 0; i < rowBytes; i += 4 {
				in := srcRow[i : i+4]
				out := dstRow[i : i+4]
				out[0], out[1], out[2], out[3] = 0, in[1], 0, in[0]
			}

		case SwizzleProfileNormalMapNOHQ:
			for i := 0; i < rowBytes; i += 4 {
				in := srcRow[i : i+4]
				out := dstRow[i : i+4]
				out[0], out[1], out[2], out[3] = 0, in[1], 0, 255-in[0]
			}

		case SwizzleProfileSMDIToGS:
			for i := 0; i < rowBytes; i += 4 {
				in := srcRow[i : i+4]
				out := dstRow[i : i+4]
				out[0], out[1], out[2], out[3] = in[2], in[1], 0, 255
			}

		case SwizzleProfileTerrainNormalSpecularSYxX:
			for i := 0; i < rowBytes; i += 4 {
				in := srcRow[i : i+4]
				out := dstRow[i : i+4]
				out[0], out[1], out[2], out[3] = in[3], in[1], 0, in[0]
			}

		default:
			// Identity profiles still fill dst when this helper is called directly.
			copy(dstRow, srcRow)
		}
	}

	return dst, nil
}
