//go:build amd64 && !purego

#include "textflag.h"

TEXT ·addBytesSSE2(SB), NOSPLIT, $0-24
	MOVQ dst+0(FP), DI
	MOVQ src+8(FP), SI
	MOVQ n+16(FP), CX
sse_add_loop:
	MOVOU (DI), X0
	MOVOU (SI), X1
	PADDB X1, X0
	MOVOU X0, (DI)
	ADDQ $16, DI
	ADDQ $16, SI
	SUBQ $16, CX
	JNZ sse_add_loop
	RET

TEXT ·addBytesAVX2(SB), NOSPLIT, $0-24
	MOVQ dst+0(FP), DI
	MOVQ src+8(FP), SI
	MOVQ n+16(FP), CX
avx_add_loop:
	VMOVDQU (DI), Y0
	VPADDB (SI), Y0, Y0
	VMOVDQU Y0, (DI)
	ADDQ $32, DI
	ADDQ $32, SI
	SUBQ $32, CX
	JNZ avx_add_loop
	VZEROUPPER
	RET

TEXT ·addByteSSE2(SB), NOSPLIT, $0-24
	MOVQ dst+0(FP), DI
	MOVQ word+8(FP), AX
	MOVQ n+16(FP), CX
	MOVQ AX, X0
	PUNPCKLQDQ X0, X0
sse_fill_loop:
	MOVOU (DI), X1
	PADDB X0, X1
	MOVOU X1, (DI)
	ADDQ $16, DI
	SUBQ $16, CX
	JNZ sse_fill_loop
	RET

TEXT ·addByteAVX2(SB), NOSPLIT, $0-24
	MOVQ dst+0(FP), DI
	MOVQ word+8(FP), AX
	MOVQ n+16(FP), CX
	MOVQ AX, X0
	VPBROADCASTQ X0, Y0
avx_fill_loop:
	VMOVDQU (DI), Y1
	VPADDB Y0, Y1, Y1
	VMOVDQU Y1, (DI)
	ADDQ $32, DI
	SUBQ $32, CX
	JNZ avx_fill_loop
	VZEROUPPER
	RET
