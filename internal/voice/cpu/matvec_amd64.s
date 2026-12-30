//go:build !purego

#include "textflag.h"

// Process four rows at once. Each weight is loaded once for both hops,
// and each input vector is used in all four rows.
TEXT ·matVecAVX2(SB), NOSPLIT, $0-56
	MOVQ w+0(FP), SI
	MOVQ x0+8(FP), AX
	MOVQ x1+16(FP), BX
	MOVQ y0+24(FP), DI
	MOVQ y1+32(FP), DX
	MOVQ cols+40(FP), R9
	MOVQ rows+48(FP), CX
	SHLQ $2, R9

rows:
	VXORPS Y0, Y0, Y0
	VXORPS Y1, Y1, Y1
	VXORPS Y2, Y2, Y2
	VXORPS Y3, Y3, Y3
	VXORPS Y4, Y4, Y4
	VXORPS Y5, Y5, Y5
	VXORPS Y6, Y6, Y6
	VXORPS Y7, Y7, Y7
	LEAQ (SI)(R9*2), R10
	XORQ R8, R8

cols:
	VMOVUPS (AX)(R8*1), Y8
	VMOVUPS (BX)(R8*1), Y9
	VMOVUPS (SI), Y10
	VMOVUPS (SI)(R9*1), Y11
	VMOVUPS (R10), Y12
	VMOVUPS (R10)(R9*1), Y13
	VFMADD231PS Y10, Y8, Y0
	VFMADD231PS Y10, Y9, Y4
	VFMADD231PS Y11, Y8, Y1
	VFMADD231PS Y11, Y9, Y5
	VFMADD231PS Y12, Y8, Y2
	VFMADD231PS Y12, Y9, Y6
	VFMADD231PS Y13, Y8, Y3
	VFMADD231PS Y13, Y9, Y7
	ADDQ $32, SI
	ADDQ $32, R10
	ADDQ $32, R8
	CMPQ R8, R9
	JLT cols

	// Pack the four row sums in each 128-bit half before combining halves.
	VHADDPS Y1, Y0, Y0
	VHADDPS Y3, Y2, Y2
	VHADDPS Y5, Y4, Y4
	VHADDPS Y7, Y6, Y6
	VHADDPS Y2, Y0, Y0
	VHADDPS Y6, Y4, Y4
	VEXTRACTF128 $1, Y0, X1
	VEXTRACTF128 $1, Y4, X5
	VADDPS X1, X0, X0
	VADDPS X5, X4, X4
	VMOVUPS X0, (DI)
	VMOVUPS X4, (DX)

	LEAQ (R10)(R9*1), SI
	ADDQ $16, DI
	ADDQ $16, DX
	SUBQ $4, CX
	JNZ rows
	VZEROUPPER
	RET

// Eight independent channels per iteration. Keep the scalar operation
// order (no FMA) so recurrence does not accumulate rounding differences.
TEXT ·recurrenceAVX2(SB), NOSPLIT, $0-40
 MOVQ a+0(FP), AX
 MOVQ decay+8(FP), BX
 MOVQ c+16(FP), CX
 MOVQ state+24(FP), DX
 MOVQ film+32(FP), SI
 XORQ DI, DI
 VXORPS Y0, Y0, Y0
 MOVL $0x3f800000, R8
 MOVD R8, X1
 VBROADCASTSS X1, Y1
channels:
 VMOVUPS (AX)(DI*1), Y2
 VMOVUPS (BX)(DI*1), Y3
 VMULPS (DX)(DI*1), Y3, Y4
 VSUBPS Y3, Y1, Y5
 VMULPS Y2, Y5, Y5
 VADDPS Y5, Y4, Y4
 VMOVUPS Y4, (DX)(DI*1)
 VMULPS (CX)(DI*1), Y4, Y5
 VADDPS Y5, Y2, Y2
 TESTQ SI, SI
 JZ relu
 VADDPS (SI)(DI*1), Y1, Y5
 VMULPS Y5, Y2, Y2
 VADDPS 4096(SI)(DI*1), Y2, Y2
relu:
 VMAXPS Y2, Y0, Y2
 VMOVUPS Y2, (AX)(DI*1)
 ADDQ $32, DI
 CMPQ DI, $4096
 JNE channels
 VZEROUPPER
 RET
