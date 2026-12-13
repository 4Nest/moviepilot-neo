package filter

// 单遍 ASCII 词元与 UTF-8 标志位图（用于合并扫描 L1/L2/L3 与 DV 判别的全部高频词元，
// 替代 40+ 次重复 hasBoundedTokenFold / containsFold 与绝大多数常规正则状态机）。
const (
	ft4K uint64 = 1 << iota
	ft1080P
	ft720P
	ft480P
	ftBluRay
	ftRemux
	ftPureWebDL
	ftWebRip
	ftWebWord
	ftBDRipAll
	ftHDTV
	ftDVD
	ftBDEncode
	ftBDDisc
	ftBDGuard
	ftCAMStrict
	ftTS
	ftHighSrc
	ftH265
	ftHEVCOnly
	ftH264
	ftAV1
	ftDV
	ftDolbyWord
	ftHybrid
	ftHDR10Plus
	ftHDR10
	ftHDR
	ftHDRPlus
	ftHDRVivid
	ftVivid
	ftHLG
	ftEDR
	ftSDR
	ftUHD
	ftCompFull
	ftDIY
	ft3D
	ftAtmos
	ftDDPA
	ftTrueHD
	ftFLAC
	ftDTSPrefix
	ftGB
	ftCNSubASCII
	ftP8Hint
	ftP7Hint
	ftP5Hint
	ftHQ
	ftHighAudioHint
	ftCompleteHint
	ft60FPS
	ftMa10pHint
	ftHasNegZH
	ftHasNonASCII
	ftHasCNSubZH
	ftHasCNSubExactZH
	ftHasDolbyZH
	ftSingleLayerZH
	ftDualLayerZH
	ftHasFX
	ftHasMandarin
	ftHasCantonese
	ftHasNoRepost
)

func toLowerASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func equalsLowerASCII(s string, lit string) bool {
	if len(s) != len(lit) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if toLowerASCIIByte(s[i]) != lit[i] {
			return false
		}
	}
	return true
}

func hasPrefixLowerASCII(s string, lit string) bool {
	if len(s) < len(lit) {
		return false
	}
	for i := 0; i < len(lit); i++ {
		if toLowerASCIIByte(s[i]) != lit[i] {
			return false
		}
	}
	return true
}

func isASCIIAlphaFilter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// scanCombinedTokens 在单遍线性字节扫描中同步提取全部定界 ASCII 词元与 UTF-8 语言/否定线索，零堆分配。
func scanCombinedTokens(s string) uint64 {
	var bits uint64
	n := len(s)
	i := 0
	for i < n {
		b := s[i]
		if b >= 0x80 {
			bits |= ftHasNonASCII
			// 同步检测中文否定字、中文字符提示、杜比/单层/双层/中字精确短语/粤/国/特/禁转线索（严格按 UTF-8 首字节长度步进）
			if b >= 0xE0 && b <= 0xEF && i+2 < n {
				b1, b2 := s[i+1], s[i+2]
				switch b {
				case 0xE4:
					// 中(E4B8AD) / 不(E4B88D)
					if b1 == 0xB8 && b2 == 0xAD {
						bits |= ftHasCNSubZH
						if i+5 < n && s[i+3] == 0xE5 && s[i+4] == 0xAD && s[i+5] == 0x97 {
							bits |= ftHasCNSubExactZH // 中字(E4B8AD E5AD97)
						} else if i+5 < n && s[i+3] == 0xE6 && s[i+4] == 0x96 && s[i+5] == 0x87 {
							bits |= ftHasCNSubExactZH // 中文(E4B8AD E69687)
						}
					} else if b1 == 0xB8 && b2 == 0x8D {
						bits |= ftHasNegZH // 不(用于 不是/不含/不包含/不包括)
					}
				case 0xE5:
					// 国(E59BBD) 國(E59C8B) 内(E58685) 內(E585A7) 双(E58F8C) 单(E58D95) 單(E596AE)
					switch {
					case b1 == 0x9B && b2 == 0xBD:
						bits |= ftHasCNSubZH | ftHasMandarin
						if i+5 < n && s[i+3] == 0xE8 && s[i+4] == 0xAF && s[i+5] == 0xAD {
							bits |= ftHasCNSubExactZH // 国语(E59BBD E8AFAD)
						}
					case b1 == 0x9C && b2 == 0x8B:
						bits |= ftHasCNSubZH | ftHasMandarin
						if i+5 < n && s[i+3] == 0xE8 && s[i+4] == 0xAA && s[i+5] == 0x9E {
							bits |= ftHasCNSubExactZH // 國語(E59C8B E8AA9E)
						}
					case b1 == 0x86 && b2 == 0x85:
						bits |= ftHasCNSubZH
					case b1 == 0x85 && b2 == 0xA7:
						bits |= ftHasCNSubZH
					case b1 == 0x8F && b2 == 0x8C:
						bits |= ftHasCNSubZH
						// 双层(E58F8C E5B182)
						if i+5 < n && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0x82 {
							bits |= ftDualLayerZH
						}
					case b1 == 0x8D && b2 == 0x95:
						// 单层(E58D95 E5B182)
						if i+5 < n && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0x82 {
							bits |= ftSingleLayerZH
						}
					case b1 == 0x96 && b2 == 0xAE:
						// 單層(E596AE E5B1A4)
						if i+5 < n && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0xA4 {
							bits |= ftSingleLayerZH
						}
					}
				case 0xE6:
					// 否定首字: 无(E697A0) 没(E6B2A1) 沒(E6B292) 未(E69CAA)
					if (b1 == 0x97 && b2 == 0xA0) || (b1 == 0xB2 && (b2 == 0xA1 || b2 == 0x92)) || (b1 == 0x9C && b2 == 0xAA) {
						bits |= ftHasNegZH
					} else if b1 == 0x9D && b2 == 0x9C {
						bits |= ftHasDolbyZH // 杜(E69D9C)
					} else if (b1 == 0xB1 && b2 == 0x89) || (b1 == 0xBC && b2 == 0xA2) {
						bits |= ftHasCNSubZH // 汉 / 漢
					}
				case 0xE7:
					// 無(E784A1)
					if b1 == 0x84 && b2 == 0xA1 {
						bits |= ftHasNegZH
					}
					// 简(E7AE80) 簡(E7B0A1) 繁(E7B981) 特(E789B9) 禁(E7A681) 粤(E7B2A4) 粵(E7B2B5)
					switch {
					case b1 == 0xAE && b2 == 0x80:
						bits |= ftHasCNSubZH
						if i+5 < n && s[i+3] == 0xE4 && s[i+4] == 0xBD && s[i+5] == 0x93 {
							bits |= ftHasCNSubExactZH // 简体(E7AE80 E4BD93)
						} else if i+5 < n && s[i+3] == 0xE7 && s[i+4] == 0xB9 && s[i+5] == 0x81 {
							bits |= ftHasCNSubExactZH // 简繁(E7AE80 E7B981)
						}
					case b1 == 0xB0 && b2 == 0xA1:
						bits |= ftHasCNSubZH
						if i+5 < n && s[i+3] == 0xE9 && s[i+4] == 0xAB && s[i+5] == 0x94 {
							bits |= ftHasCNSubExactZH // 簡體(E7B0A1 E9AB94)
						} else if i+5 < n && s[i+3] == 0xE7 && s[i+4] == 0xB9 && s[i+5] == 0x81 {
							bits |= ftHasCNSubExactZH // 簡繁(E7B0A1 E7B981)
						}
					case b1 == 0xB9 && b2 == 0x81:
						bits |= ftHasCNSubZH
						if i+5 < n && s[i+3] == 0xE9 && s[i+4] == 0xAB && s[i+5] == 0x94 {
							bits |= ftHasCNSubExactZH // 繁體(E7B981 E9AB94)
						} else if i+5 < n && s[i+3] == 0xE4 && s[i+4] == 0xBD && s[i+5] == 0x93 {
							bits |= ftHasCNSubExactZH // 繁体(E7B981 E4BD93)
						}
					case b1 == 0x89 && b2 == 0xB9:
						bits |= ftHasFX
					case b1 == 0xA6 && b2 == 0x81:
						bits |= ftHasNoRepost
					case (b1 == 0xB2 && b2 == 0xA4) || (b1 == 0xB2 && b2 == 0xB5):
						bits |= ftHasCantonese
					}
				case 0xE9:
					// 非(E99D9E)
					if b1 == 0x9D && b2 == 0x9E {
						bits |= ftHasNegZH
					} else if b1 == 0x9B && b2 == 0x99 {
						bits |= ftHasCNSubZH // 雙(E99B99)
						// 雙層(E99B99 E5B1A4)
						if i+5 < n && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0xA4 {
							bits |= ftDualLayerZH
						}
					}
				case 0xE8:
					// 菁(E88F81) 触发菁彩HDR检测
					if b1 == 0x8F && b2 == 0x81 {
						bits |= ftVivid
					}
				}
				i += 3
				continue
			}
			if b >= 0xC2 && b <= 0xDF && i+1 < n {
				i += 2
			} else if b >= 0xF0 && b <= 0xF4 && i+3 < n {
				i += 4
			} else {
				i++
			}
			continue
		}

		if !isASCIIAlphaNumFilter(b) {
			i++
			continue
		}

		start := i
		i++
		for i < n && isASCIIAlphaNumFilter(s[i]) {
			i++
		}
		end := i
		tok := s[start:end]
		tLen := end - start

		// 扫描词内 p5/P5（排除 ddP5/DDP5）以及 60帧 等跨字面量触发
		for k := 0; k+1 < tLen; k++ {
			if (tok[k] == 'p' || tok[k] == 'P') && tok[k+1] == '5' {
				if (start+k) == 0 || (s[start+k-1] != 'd' && s[start+k-1] != 'D') {
					bits |= ftP5Hint
					break
				}
			}
		}

		// 检查常见前导拼接分隔符（'-', '.', '+', '_'）构成的复合词元
		if end < n {
			sep := s[end]
			switch sep {
			case '+':
				afterPlusEnd := end + 1
				rightDelim := afterPlusEnd >= n || !isASCIIAlphaNumFilter(s[afterPlusEnd])
				if rightDelim {
					if equalsLowerASCII(tok, "hdr10") {
						bits |= ftHDR10Plus | ftHDR
					} else if equalsLowerASCII(tok, "hdr") {
						bits |= ftHDRPlus | ftHDR
					} else if equalsLowerASCII(tok, "dd") {
						bits |= ftHighAudioHint
					}
				} else if equalsLowerASCII(tok, "bl") && hasPrefixLowerASCII(s[afterPlusEnd:], "el") {
					bits |= ftP7Hint
				} else if equalsLowerASCII(tok, "dd") {
					bits |= ftHighAudioHint
				}
			case '-':
				if end+1 < n && isASCIIAlphaNumFilter(s[end+1]) {
					e2 := end + 2
					for e2 < n && isASCIIAlphaNumFilter(s[e2]) {
						e2++
					}
					tok2 := s[end+1 : e2]
					switch toLowerASCIIByte(tok[0]) {
					case 'w':
						if equalsLowerASCII(tok, "web") {
							if equalsLowerASCII(tok2, "dl") {
								bits |= ftPureWebDL | ftHighSrc
							} else if equalsLowerASCII(tok2, "rip") {
								bits |= ftWebRip
							}
						}
					case 'b':
						if equalsLowerASCII(tok, "blu") && equalsLowerASCII(tok2, "ray") {
							bits |= ftBluRay | ftBDGuard | ftHighSrc
						}
					case 'm':
						if equalsLowerASCII(tok, "mpeg") && equalsLowerASCII(tok2, "2") {
							bits |= ftHighSrc
						}
					case 'd':
						if equalsLowerASCII(tok, "dts") {
							bits |= ftDTSPrefix | ftHighAudioHint
						}
					case 'e':
						if equalsLowerASCII(tok, "e") && equalsLowerASCII(tok2, "ac") {
							bits |= ftHighAudioHint
						}
					case 'z':
						if equalsLowerASCII(tok, "zh") && (equalsLowerASCII(tok2, "cn") || equalsLowerASCII(tok2, "tw") || equalsLowerASCII(tok2, "hans") || equalsLowerASCII(tok2, "hant")) {
							bits |= ftCNSubASCII
						}
					}
				}
			case '.':
				if end+1 < n && isASCIIAlphaNumFilter(s[end+1]) {
					e2 := end + 2
					for e2 < n && isASCIIAlphaNumFilter(s[e2]) {
						e2++
					}
					tok2 := s[end+1 : e2]
					switch toLowerASCIIByte(tok[0]) {
					case 'h':
						if equalsLowerASCII(tok, "h") {
							if equalsLowerASCII(tok2, "265") {
								bits |= ftH265 | ftHEVCOnly
							} else if equalsLowerASCII(tok2, "264") {
								bits |= ftH264
							}
						}
					case 'x':
						if equalsLowerASCII(tok, "x") {
							if equalsLowerASCII(tok2, "265") {
								bits |= ftH265 | ftBDEncode
							} else if equalsLowerASCII(tok2, "264") {
								bits |= ftH264
							}
						}
					case 'd':
						if equalsLowerASCII(tok, "dvhe") || equalsLowerASCII(tok, "dvh1") {
							if equalsLowerASCII(tok2, "08") {
								bits |= ftP8Hint
							} else if equalsLowerASCII(tok2, "07") {
								bits |= ftP7Hint
							} else if equalsLowerASCII(tok2, "05") {
								bits |= ftP5Hint
							}
						}
					}
				}
			case '_':
				if equalsLowerASCII(tok, "ma10p") {
					bits |= ftMa10pHint
				} else if equalsLowerASCII(tok, "zh") && end+1 < n && isASCIIAlphaNumFilter(s[end+1]) {
					e2 := end + 2
					for e2 < n && isASCIIAlphaNumFilter(s[e2]) {
						e2++
					}
					tok2 := s[end+1 : e2]
					if equalsLowerASCII(tok2, "cn") || equalsLowerASCII(tok2, "tw") || equalsLowerASCII(tok2, "hans") || equalsLowerASCII(tok2, "hant") {
						bits |= ftCNSubASCII
					}
				}
			}
		}

		// 检查前置缀字符非字母边界匹配类词（TrueHD7.1 / DDPA5.1 / FLACx2 / DTSX7.1 / DDP5.1 / DVHDR）
		if tLen >= 4 {
			switch toLowerASCIIByte(tok[0]) {
			case 't':
				if hasPrefixLowerASCII(tok, "truehd") && (tLen == 6 || !isASCIIAlphaFilter(tok[6])) {
					bits |= ftTrueHD | ftHighAudioHint
				}
			case 'd':
				if hasPrefixLowerASCII(tok, "ddpa") && (tLen == 4 || !isASCIIAlphaFilter(tok[4])) {
					bits |= ftDDPA
				} else if hasPrefixLowerASCII(tok, "ddp") && (tLen == 3 || (tok[3] >= '0' && tok[3] <= '9')) {
					bits |= ftHighAudioHint
				} else if hasPrefixLowerASCII(tok, "dts") {
					bits |= ftDTSPrefix | ftHighAudioHint
				} else if tLen >= 5 && hasPrefixLowerASCII(tok, "dvhdr") {
					bits |= ftDV
				}
			case 'f':
				if hasPrefixLowerASCII(tok, "flac") {
					if tLen == 4 || !isASCIIAlphaFilter(tok[4]) ||
						(tLen == 6 && toLowerASCIIByte(tok[4]) == 'x' && tok[5] >= '1' && tok[5] <= '9') {
						bits |= ftFLAC | ftHighAudioHint
					}
				}
			}
		}

		// 处理标准定界词（switch (tLen, firstLowerChar) 高速分发，零切片分配）
		if tLen < 2 || tLen > 12 {
			continue
		}
		switch toLowerASCIIByte(tok[0]) {
		case '1':
			if equalsLowerASCII(tok, "1080p") || equalsLowerASCII(tok, "1080i") {
				bits |= ft1080P
			} else if equalsLowerASCII(tok, "1440x1080") {
				bits |= ftHighSrc
			}
		case '2':
			if equalsLowerASCII(tok, "2160p") {
				bits |= ft4K | ftHighSrc
			} else if equalsLowerASCII(tok, "2160i") {
				bits |= ft4K
			}
		case '3':
			if equalsLowerASCII(tok, "3d") {
				bits |= ft3D
			}
		case '4':
			if equalsLowerASCII(tok, "4k") {
				bits |= ft4K
			} else if equalsLowerASCII(tok, "480p") || equalsLowerASCII(tok, "480i") {
				bits |= ft480P
			}
		case '5':
			if equalsLowerASCII(tok, "576p") || equalsLowerASCII(tok, "576i") {
				bits |= ft480P
			}
		case '6':
			if equalsLowerASCII(tok, "60fps") {
				bits |= ft60FPS
			}
		case '7':
			if equalsLowerASCII(tok, "720p") || equalsLowerASCII(tok, "720i") {
				bits |= ft720P
			}
		case 'a':
			if equalsLowerASCII(tok, "atmos") {
				bits |= ftAtmos
			} else if equalsLowerASCII(tok, "avc") {
				bits |= ftH264
			} else if equalsLowerASCII(tok, "av1") {
				bits |= ftAV1
			}
		case 'b':
			switch {
			case equalsLowerASCII(tok, "bluray"):
				bits |= ftBluRay | ftBDGuard | ftHighSrc
			case equalsLowerASCII(tok, "bdremux"):
				bits |= ftRemux | ftHighSrc
			case equalsLowerASCII(tok, "bdrip"):
				bits |= ftBDRipAll | ftBDEncode | ftHighSrc
			case equalsLowerASCII(tok, "brrip"):
				bits |= ftBDRipAll | ftBDEncode
			case equalsLowerASCII(tok, "bdmv") || equalsLowerASCII(tok, "bd66") || equalsLowerASCII(tok, "bd100"):
				bits |= ftBDDisc | ftBDGuard
			case equalsLowerASCII(tok, "bd50") || equalsLowerASCII(tok, "bd25") || equalsLowerASCII(tok, "minibd"):
				bits |= ftBDDisc
			case equalsLowerASCII(tok, "big5"):
				bits |= ftCNSubASCII
			}
		case 'c':
			switch {
			case equalsLowerASCII(tok, "chs") || equalsLowerASCII(tok, "cht"):
				bits |= ftCNSubASCII
			case equalsLowerASCII(tok, "complete"):
				bits |= ftCompFull | ftCompleteHint
			case equalsLowerASCII(tok, "cam"):
				bits |= ftCAMStrict
			}
		case 'd':
			switch {
			case equalsLowerASCII(tok, "dv") || equalsLowerASCII(tok, "dovi") || equalsLowerASCII(tok, "dolbyvision"):
				bits |= ftDV
			case equalsLowerASCII(tok, "dolby"):
				bits |= ftDolbyWord
			case equalsLowerASCII(tok, "diy"):
				bits |= ftDIY
			case equalsLowerASCII(tok, "dvd") || equalsLowerASCII(tok, "dvdrip") || equalsLowerASCII(tok, "dvd5") || equalsLowerASCII(tok, "dvd9"):
				bits |= ftDVD
			case equalsLowerASCII(tok, "dvdscr"):
				bits |= ftCAMStrict
			}
		case 'e':
			if equalsLowerASCII(tok, "edr") {
				bits |= ftEDR
			} else if equalsLowerASCII(tok, "encode") {
				bits |= ftBDEncode
			} else if equalsLowerASCII(tok, "eac3") {
				bits |= ftHighAudioHint
			}
		case 'f':
			if equalsLowerASCII(tok, "full") {
				bits |= ftCompFull | ftCompleteHint
			} else if equalsLowerASCII(tok, "fin") {
				bits |= ftCompleteHint
			} else if equalsLowerASCII(tok, "fel") {
				bits |= ftP7Hint
			}
		case 'g':
			if equalsLowerASCII(tok, "gb") {
				bits |= ftGB
			}
		case 'h':
			switch {
			case equalsLowerASCII(tok, "hdr10"):
				bits |= ftHDR10 | ftHDR
			case equalsLowerASCII(tok, "hdr"):
				bits |= ftHDR
			case equalsLowerASCII(tok, "hdr10p") || equalsLowerASCII(tok, "hdr10plus"):
				bits |= ftHDR10Plus | ftHDR
			case equalsLowerASCII(tok, "hdrvivid"):
				bits |= ftHDRVivid | ftHDR
			case equalsLowerASCII(tok, "hlg"):
				bits |= ftHLG
			case equalsLowerASCII(tok, "hybrid"):
				bits |= ftHybrid
			case equalsLowerASCII(tok, "hevc") || equalsLowerASCII(tok, "h265"):
				bits |= ftH265 | ftHEVCOnly
			case equalsLowerASCII(tok, "h264"):
				bits |= ftH264
			case equalsLowerASCII(tok, "hdtv"):
				bits |= ftHDTV | ftHighSrc
			case equalsLowerASCII(tok, "hdtvraw"):
				bits |= ftHighSrc
			case equalsLowerASCII(tok, "hdcam") || equalsLowerASCII(tok, "hdts") || equalsLowerASCII(tok, "hdtc"):
				bits |= ftCAMStrict
			case equalsLowerASCII(tok, "hq"):
				bits |= ftHQ
			}
		case 'j':
			if equalsLowerASCII(tok, "jpsc") || equalsLowerASCII(tok, "jptc") {
				bits |= ftCNSubASCII
			}
		case 'l':
			if equalsLowerASCII(tok, "lpcm") {
				bits |= ftHighAudioHint
			}
		case 'm':
			if equalsLowerASCII(tok, "muhd") {
				bits |= ftBDEncode
			} else if equalsLowerASCII(tok, "mel") {
				bits |= ftP7Hint
			} else if equalsLowerASCII(tok, "minibd") {
				bits |= ftBDDisc
			} else if equalsLowerASCII(tok, "mpeg2") {
				bits |= ftHighSrc
			}
		case 'p':
			if equalsLowerASCII(tok, "p8") {
				bits |= ftP8Hint
			} else if equalsLowerASCII(tok, "p7") {
				bits |= ftP7Hint
			} else if equalsLowerASCII(tok, "profile") {
				bits |= ftP8Hint | ftP7Hint | ftP5Hint
			}
		case 'r':
			if equalsLowerASCII(tok, "remux") {
				bits |= ftRemux | ftHighSrc
			}
		case 's':
			if equalsLowerASCII(tok, "sdr") {
				bits |= ftSDR
			} else if equalsLowerASCII(tok, "scr") {
				bits |= ftCAMStrict
			}
		case 't':
			if equalsLowerASCII(tok, "ts") {
				bits |= ftTS
			} else if equalsLowerASCII(tok, "tc") || equalsLowerASCII(tok, "telesync") || equalsLowerASCII(tok, "telecine") {
				bits |= ftCAMStrict
			}
		case 'u':
			switch {
			case equalsLowerASCII(tok, "uhd") || equalsLowerASCII(tok, "ultrahd"):
				bits |= ftUHD
			case equalsLowerASCII(tok, "uhdtv"):
				bits |= ftHDTV | ftHighSrc
			case equalsLowerASCII(tok, "uhdremux"):
				bits |= ftRemux | ftHighSrc
			case equalsLowerASCII(tok, "uhdbdrip") || equalsLowerASCII(tok, "uhdbrrip"):
				bits |= ftBDRipAll
			}
		case 'v':
			if equalsLowerASCII(tok, "vivid") {
				bits |= ftVivid
			}
		case 'w':
			switch {
			case equalsLowerASCII(tok, "webdl"):
				bits |= ftPureWebDL | ftHighSrc
			case equalsLowerASCII(tok, "webrip"):
				bits |= ftWebRip | ftHighSrc
			case equalsLowerASCII(tok, "web"):
				bits |= ftWebWord
			}
		case 'x':
			switch {
			case equalsLowerASCII(tok, "x265"):
				bits |= ftH265 | ftBDEncode
			case equalsLowerASCII(tok, "x264"):
				bits |= ftH264
			case equalsLowerASCII(tok, "x2160"):
				bits |= ft4K
			case equalsLowerASCII(tok, "x1080"):
				bits |= ft1080P
			case equalsLowerASCII(tok, "x720"):
				bits |= ft720P
			}
		case 'z':
			if equalsLowerASCII(tok, "zhcn") || equalsLowerASCII(tok, "zhtw") || equalsLowerASCII(tok, "zhhans") || equalsLowerASCII(tok, "zhhant") {
				bits |= ftCNSubASCII
			}
		}
	}
	return bits
}
