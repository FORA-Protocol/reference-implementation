// Package gatefixtures_test holds one planted violation for each size and complexity
// limit in .golangci.yml, each at the smallest size the limit refuses, in a test file.
// The gate package requires every one of them to keep firing here, so a limit
// that is loosened, switched off, or excluded for this kind of file fails the
// build. Nothing imports it.
package gatefixtures_test

// Cyclomatic has cyclomatic complexity 11: one path plus 10 branches.
func Cyclomatic(n int) int {
	if n == 0 {
		n++
	}
	if n == 1 {
		n++
	}
	if n == 2 {
		n++
	}
	if n == 3 {
		n++
	}
	if n == 4 {
		n++
	}
	if n == 5 {
		n++
	}
	if n == 6 {
		n++
	}
	if n == 7 {
		n++
	}
	if n == 8 {
		n++
	}
	if n == 9 {
		n++
	}
	return n
}

// Cognitive has cognitive complexity 16.
func Cognitive(n int) int {
	if n > 0 && n < 100 {
		n++
	}
	if n > 1 && n < 101 {
		n++
	}
	if n > 2 && n < 102 {
		n++
	}
	if n > 3 && n < 103 {
		n++
	}
	if n > 4 && n < 104 {
		n++
	}
	if n > 5 && n < 105 {
		n++
	}
	if n > 6 && n < 106 {
		n++
	}
	if n > 7 && n < 107 {
		n++
	}
	return n
}

// Statements has 51 statements.
func Statements() int {
	n := 0
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	n++
	return n
}

// Lines has a body of 81 lines.
func Lines() []int {
	return []int{
		0,
		1,
		2,
		3,
		4,
		5,
		6,
		7,
		8,
		9,
		10,
		11,
		12,
		13,
		14,
		15,
		16,
		17,
		18,
		19,
		20,
		21,
		22,
		23,
		24,
		25,
		26,
		27,
		28,
		29,
		30,
		31,
		32,
		33,
		34,
		35,
		36,
		37,
		38,
		39,
		40,
		41,
		42,
		43,
		44,
		45,
		46,
		47,
		48,
		49,
		50,
		51,
		52,
		53,
		54,
		55,
		56,
		57,
		58,
		59,
		60,
		61,
		62,
		63,
		64,
		65,
		66,
		67,
		68,
		69,
		70,
		71,
		72,
		73,
		74,
		75,
		76,
		77,
		78,
	}
}

// Arguments takes 6 arguments.
func Arguments(a0, a1, a2, a3, a4, a5 int) int {
	// A tab and 120 characters: 121 columns at lll's tab-width 1, one more than it allows; a tab-width of 0 hides it.......
	return a0
}

// Nested holds 5 if statements inside one: nesting complexity 5.
func Nested(a bool, n int) int {
	if a {
		if n == 0 {
			n++
		}
		if n == 1 {
			n++
		}
		if n == 2 {
			n++
		}
		if n == 3 {
			n++
		}
		if n == 4 {
			n++
		}
	}
	return n
}

// Maintainability has a maintainability index of 19.
func Maintainability(a, b int) int {
	x := a
	if x > 0 {
		x = x*2 + b - 0
	}
	if x > 1 {
		x = x*3 + b - 1
	}
	if x > 2 {
		x = x*4 + b - 2
	}
	if x > 3 {
		x = x*5 + b - 3
	}
	if x > 4 {
		x = x*6 + b - 4
	}
	if x > 5 {
		x = x*7 + b - 5
	}
	if x > 6 {
		x = x*8 + b - 6
	}
	if x > 7 {
		x = x*9 + b - 7
	}
	if x > 8 {
		x = x*10 + b - 8
	}
	if x > 9 {
		x = x*11 + b - 9
	}
	if x > 10 {
		x = x*12 + b - 10
	}
	if x > 11 {
		x = x*13 + b - 11
	}
	if x > 12 {
		x = x*14 + b - 12
	}
	if x > 13 {
		x = x*15 + b - 13
	}
	if x > 14 {
		x = x*16 + b - 14
	}
	if x > 15 {
		x = x*17 + b - 15
	}
	if x > 16 {
		x = x*18 + b - 16
	}
	if x > 17 {
		x = x*19 + b - 17
	}
	if x > 18 {
		x = x*20 + b - 18
	}
	if x > 19 {
		x = x*21 + b - 19
	}
	if x > 20 {
		x = x*22 + b - 20
	}
	if x > 21 {
		x = x*23 + b - 21
	}
	if x > 22 {
		x = x*24 + b - 22
	}
	if x > 23 {
		x = x*25 + b - 23
	}
	if x > 24 {
		x = x*26 + b - 24
	}
	if x > 25 {
		x = x*27 + b - 25
	}
	if x > 26 {
		x = x*28 + b - 26
	}
	if x > 27 {
		x = x*29 + b - 27
	}
	if x > 28 {
		x = x*30 + b - 28
	}
	if x > 29 {
		x = x*31 + b - 29
	}
	if x > 30 {
		x = x*32 + b - 30
	}
	if x > 31 {
		x = x*33 + b - 31
	}
	if x > 32 {
		x = x*34 + b - 32
	}
	if x > 33 {
		x = x*35 + b - 33
	}
	if x > 34 {
		x = x*36 + b - 34
	}
	if x > 35 {
		x = x*37 + b - 35
	}
	if x > 36 {
		x = x*38 + b - 36
	}
	if x > 37 {
		x = x*39 + b - 37
	}
	if x > 38 {
		x = x*40 + b - 38
	}
	if x > 39 {
		x = x*41 + b - 39
	}
	if x > 40 {
		x = x*42 + b - 40
	}
	if x > 41 {
		x = x*43 + b - 41
	}
	if x > 42 {
		x = x*44 + b - 42
	}
	if x > 43 {
		x = x*45 + b - 43
	}
	if x > 44 {
		x = x*46 + b - 44
	}
	if x > 45 {
		x = x*47 + b - 45
	}
	if x > 46 {
		x = x*48 + b - 46
	}
	if x > 47 {
		x = x*49 + b - 47
	}
	if x > 48 {
		x = x*50 + b - 48
	}
	if x > 49 {
		x = x*51 + b - 49
	}
	return x
}

// The comment lines below pad the file to 501 lines.
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
//
// One line more than revive file-length-limit allows.
