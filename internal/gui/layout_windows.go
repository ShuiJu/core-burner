package gui

const (
	panelMargin = 24
	panelInset  = 16
	parameterY  = 130
	parameterH  = 181
	runY        = 323
	runH        = 154
	runErrorH   = 178
	gridTopGap  = 47
	gridCardH   = 51
	gridGap     = 7
	gridRailW   = 9
)

// Layout is expressed in 96-DPI units. Fixed sections never move with the
// grid; only tile contents inside grid are offset by the scroll position.
type layout struct {
	width, height int
	parameters    rect
	run           rect
	modeLabel     rect
	modeSwitch    rect
	grid          rect
	gridHeight    int
	columns       int
	controls      [idReplay - idDuration + 1]rect
}

func makeLayout(width, height, cores int, hasError bool) layout {
	w := max(0, width-2*panelMargin)
	l := layout{
		width: width, height: height,
		parameters: box(panelMargin, parameterY, w, parameterH),
		run:        box(panelMargin, runY, w, 0),
	}
	l.fitRunCard(hasError)

	x, right := panelMargin+panelInset, width-panelMargin-panelInset
	const inputHeight = 32
	// The switch shares the card's heading row, leaving the fields below
	// unchanged at the minimum client width.
	const modeWorkerW, modeInProcessW, modeHeight, modeInset, modeGap = 96, 70, 34, 3, 2
	modeW := modeWorkerW + modeInProcessW + 2*modeInset + modeGap
	l.modeSwitch = box(right-modeW, parameterY+8, modeW, modeHeight)
	l.modeLabel = box(int(l.modeSwitch.left)-68, int(l.modeSwitch.top), 60, int(l.modeSwitch.bottom-l.modeSwitch.top))
	modeX, modeY := int(l.modeSwitch.left)+modeInset, int(l.modeSwitch.top)+modeInset
	l.controls[idModeWorker-idDuration] = box(modeX, modeY, modeWorkerW, modeHeight-2*modeInset)
	l.controls[idModeInProcess-idDuration] = box(modeX+modeWorkerW+modeGap, modeY, modeInProcessW, modeHeight-2*modeInset)

	row := parameterY + 68
	l.controls[idDuration-idDuration] = box(x, row, 104, inputHeight)
	for i, id := range [...]int{idPreset10, idPreset60, idPreset300} {
		l.controls[id-idDuration] = box(x+114+i*55, row, 49, inputHeight)
	}
	startX := x + 298 + max(0, right-x-660)/3
	l.controls[idStart-idDuration] = box(startX, row, 62, inputHeight)
	l.controls[idEnd-idDuration] = box(startX+96, row, 62, inputHeight)
	l.controls[idFPS-idDuration] = box(startX+195, row, 62, inputHeight)

	row = parameterY + 134
	l.controls[idDirectory-idDuration] = box(x, row, max(0, right-x-176), inputHeight)
	l.controls[idBrowse-idDuration] = box(right-166, row, 66, inputHeight)
	l.controls[idOpenDir-idDuration] = box(right-90, row, 90, inputHeight)
	l.controls[idPrimary-idDuration] = box(right-255, runY+12, 118, 34)
	l.controls[idReplay-idDuration] = box(right-127, runY+12, 127, 34)

	// Reserve rail width even when it is hidden so resizing or scrolling
	// cannot reflow tiles across the scrollbar's visibility threshold.
	l.columns = min(max(1, cores), max(1, (w-gridRailW+gridGap)/(145+gridGap)))
	if cores > 0 {
		rows := 1 + (cores-1)/l.columns
		l.gridHeight = rows*(gridCardH+gridGap) - gridGap
	}
	return l
}

func (l *layout) fitRunCard(hasError bool) bool {
	height := runH
	if hasError {
		height = runErrorH
	}
	bottom := int32(runY + height)
	if l.run.bottom == bottom {
		return false
	}
	l.run.bottom = bottom
	top := int(bottom) + gridTopGap
	l.grid = box(panelMargin, top, int(l.run.right-l.run.left), max(0, l.height-top-20))
	return true
}

func (l layout) control(id int) rect {
	if id < idDuration || id > idReplay {
		return rect{}
	}
	return l.controls[id-idDuration]
}

func (l layout) gridTile(row, column, offset int) rect {
	w := max(0, int(l.grid.right-l.grid.left)-gridRailW-(l.columns-1)*gridGap)
	x := int(l.grid.left) + column*gridGap
	y := int(l.grid.top) + row*(gridCardH+gridGap) - offset
	left := column * w / l.columns
	return box(x+left, y, (column+1)*w/l.columns-left, gridCardH)
}
