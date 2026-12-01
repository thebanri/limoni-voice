package main

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/thebanri/limoni-voice/assets"
	"github.com/thebanri/limoni-voice/internal/i18n"
	"github.com/thebanri/limoni/core/buffer"
	"github.com/thebanri/limoni/core/cell"
	"github.com/thebanri/limoni/core/driver"
	"github.com/thebanri/limoni/core/terminal"
	"github.com/thebanri/limoni/graphics"
	"github.com/thebanri/limoni/layout"
	"github.com/thebanri/limoni/widgets"
)

type LobbyView struct {
	// 3D OBJ Microphone State
	MicModel         graphics.Model3D
	Scale            float64
	RotX, RotY, RotZ float64
	AutoRotate       bool
	AutoRotateSpeed  float64
	StartTime        time.Time

	// Mouse Drag State
	DragActive bool
	LastDragX  int
	LastDragY  int

	// Room & Inputs
	CurrentCode      string
	NickState        *widgets.TextInputState
	CodeState        *widgets.TextInputState
	PinState         *widgets.TextInputState
	IsPinProtected   bool
	RoomLimit        int // members the room to host holds, the host included
	ToastMsg         string
	ToastTimer       int
	ActiveInput      int // 0: Nickname, 1: RoomCode to Join, 2: Host / General, 3: Host PIN
	IsConnecting     bool
	ConnectingTarget string

	// Action Callbacks
	OnStartHost      func()
	OnJoinRoom       func(code string)
	OnCancelJoin     func()
	OnCopyCode       func(code string)
	OnNewCode        func()
	OnRoomLimit      func(delta int) // − / + beside the room limit
	OnOpenTestModal  func()
	OnOpenRelayModal func()
	OnCycleLanguage  func()

	// Servers (servers.go): the list, and what its buttons do.
	Servers        []Server
	OnOpenServer   func(Server)
	OnNewServer    func()
	OnAddServer    func() // the key in the join field
	OnRemoveServer func(Server)
	RelayURL       string
	RelayOnline    bool
	RelayStatus    string
}

func GenerateMicrophoneModel() graphics.Model3D {
	var model graphics.Model3D
	model.Name = "Studio Microphone"
	model.Vertices = []graphics.Vertex3D{}
	model.Faces = [][]int{}
	model.FaceColors = []cell.Color{}

	// Helper to add a circular ring of vertices
	addRing := func(y float64, r float64, segs int) int {
		start := len(model.Vertices)
		for i := 0; i < segs; i++ {
			angle := float64(i) * 2.0 * math.Pi / float64(segs)
			model.Vertices = append(model.Vertices, graphics.Vertex3D{
				X: r * math.Cos(angle),
				Y: y,
				Z: r * math.Sin(angle),
			})
		}
		return start
	}

	// Helper to bridge two rings with quad faces
	bridgeRings := func(r1Start, r2Start int, segs int, col cell.Color) {
		for i := 0; i < segs; i++ {
			next := (i + 1) % segs
			face := []int{r1Start + i, r1Start + next, r2Start + next, r2Start + i}
			model.Faces = append(model.Faces, face)
			model.FaceColors = append(model.FaceColors, col)
		}
	}

	// Helper to cap a ring
	capRing := func(startIdx int, segs int, col cell.Color, pointingUp bool) {
		face := make([]int, segs)
		for i := 0; i < segs; i++ {
			if pointingUp {
				face[i] = startIdx + (segs - 1 - i)
			} else {
				face[i] = startIdx + i
			}
		}
		model.Faces = append(model.Faces, face)
		model.FaceColors = append(model.FaceColors, col)
	}

	// Helper to create a dome to a peak point
	domeToPoint := func(ringStart int, peakIdx int, segs int, col cell.Color) {
		for i := 0; i < segs; i++ {
			next := (i + 1) % segs
			face := []int{ringStart + i, ringStart + next, peakIdx}
			model.Faces = append(model.Faces, face)
			model.FaceColors = append(model.FaceColors, col)
		}
	}

	segs := 12

	// Palette
	darkMetal := cell.NewColorRGB(0x2D, 0x34, 0x36)  // Gunmetal gray
	goldMetal := cell.NewColorRGB(0xFD, 0xCB, 0x6E)  // Warm polished gold
	silverChassis := cell.NewColorRGB(220, 225, 235) // Chrome body
	meshGrill := cell.NewColorRGB(165, 172, 185)     // Classic steel condenser mesh
	blackCord := cell.NewColorRGB(0x0A, 0x0E, 0x17)  // Elastic cords

	// 1. BEVELED BASE
	baseRing1 := addRing(-1.8, 1.5, segs)
	baseRing2 := addRing(-1.65, 1.3, segs)
	baseRing3 := addRing(-1.5, 0.4, segs)

	capRing(baseRing1, segs, darkMetal, false)
	bridgeRings(baseRing1, baseRing2, segs, darkMetal)
	bridgeRings(baseRing2, baseRing3, segs, darkMetal)
	capRing(baseRing3, segs, darkMetal, true)

	// 2. TELESCOPING STEM
	stemRing1 := addRing(-1.5, 0.12, segs)
	stemRing2 := addRing(-0.4, 0.12, segs)
	bridgeRings(stemRing1, stemRing2, segs, goldMetal)

	// 3. SHOCKMOUNT OUTER RING (Suspension)
	outerRing1 := addRing(-0.05, 1.35, segs)
	outerRing2 := addRing(0.15, 1.35, segs)
	bridgeRings(outerRing1, outerRing2, segs, darkMetal)

	// 4. MICROPHONE TAPERED CAPSULE
	capsuleRing1 := addRing(-0.3, 0.48, segs) // Bottom
	capsuleRing2 := addRing(0.4, 0.82, segs)  // Mid body
	capsuleRing3 := addRing(0.5, 0.88, segs)  // Grill start
	capsuleRing4 := addRing(1.4, 0.75, segs)  // Grill top
	capsuleRing5 := addRing(1.65, 0.35, segs) // Dome ring

	domePeakIdx := len(model.Vertices)
	model.Vertices = append(model.Vertices, graphics.Vertex3D{X: 0.0, Y: 1.8, Z: 0.0})

	// Bridge capsule capsule parts
	capRing(capsuleRing1, segs, silverChassis, false)
	bridgeRings(capsuleRing1, capsuleRing2, segs, silverChassis)
	bridgeRings(capsuleRing2, capsuleRing3, segs, goldMetal) // Gold middle band
	bridgeRings(capsuleRing3, capsuleRing4, segs, meshGrill) // Main microphone grill
	bridgeRings(capsuleRing4, capsuleRing5, segs, silverChassis)
	domeToPoint(capsuleRing5, domePeakIdx, segs, silverChassis)

	// 5. SHOCKMOUNT ELASTIC SPONS / CORDS
	// We construct physical visual cords connecting outer ring to the mic body
	for i := 0; i < 4; i++ {
		angle := float64(i) * math.Pi / 2.0
		cosA := math.Cos(angle)
		sinA := math.Sin(angle)
		perpX := -sinA * 0.03
		perpZ := cosA * 0.03

		// Outer cord attachment points (with physical ribbon thickness)
		o1 := graphics.Vertex3D{X: 1.35*cosA + perpX, Y: 0.05, Z: 1.35*sinA + perpZ}
		o2 := graphics.Vertex3D{X: 1.35*cosA - perpX, Y: 0.05, Z: 1.35*sinA - perpZ}
		// Inner cord attachment points
		i1 := graphics.Vertex3D{X: 0.65*cosA + perpX, Y: 0.05, Z: 0.65*sinA + perpZ}
		i2 := graphics.Vertex3D{X: 0.65*cosA - perpX, Y: 0.05, Z: 0.65*sinA - perpZ}

		idxO1 := len(model.Vertices)
		model.Vertices = append(model.Vertices, o1)
		idxO2 := len(model.Vertices)
		model.Vertices = append(model.Vertices, o2)
		idxI2 := len(model.Vertices)
		model.Vertices = append(model.Vertices, i2)
		idxI1 := len(model.Vertices)
		model.Vertices = append(model.Vertices, i1)

		// Valid 4-vertex quad face forming the cord ribbon
		model.Faces = append(model.Faces, []int{idxO1, idxO2, idxI2, idxI1})
		model.FaceColors = append(model.FaceColors, blackCord)
	}

	// 6. YOKE STEM TO SHOCKMOUNT CONNECTOR
	// Visual support bar from the stand stem up to the shockmount bottom
	c1 := graphics.Vertex3D{X: -0.04, Y: -0.4, Z: 0.0}
	c2 := graphics.Vertex3D{X: 0.04, Y: -0.4, Z: 0.0}
	c3 := graphics.Vertex3D{X: 0.04, Y: -0.05, Z: -1.35}
	c4 := graphics.Vertex3D{X: -0.04, Y: -0.05, Z: -1.35}

	idxC1 := len(model.Vertices)
	model.Vertices = append(model.Vertices, c1)
	idxC2 := len(model.Vertices)
	model.Vertices = append(model.Vertices, c2)
	idxC3 := len(model.Vertices)
	model.Vertices = append(model.Vertices, c3)
	idxC4 := len(model.Vertices)
	model.Vertices = append(model.Vertices, c4)

	model.Faces = append(model.Faces, []int{idxC1, idxC2, idxC3, idxC4})
	model.FaceColors = append(model.FaceColors, darkMetal)

	model.Normalize(2.0)
	return model
}

func loadMicrophoneModel() graphics.Model3D {
	if model, err := graphics.ParseOBJ(bytes.NewReader(assets.MicrophoneOBJ)); err == nil && len(model.Vertices) > 0 {
		model.Normalize(2.0)
		return model
	}
	// Procedural fallback, should the embedded model ever fail to parse.
	return GenerateMicrophoneModel()
}

func NewLobbyView() *LobbyView {
	code := GenerateRoomCode()
	nickState := widgets.NewTextInputState()
	nickState.SetValue("User_" + code[:4])

	codeState := widgets.NewTextInputState()
	pinState := widgets.NewTextInputState()

	return &LobbyView{
		MicModel:        loadMicrophoneModel(),
		Scale:           4.8,
		RotX:            15.0,
		RotY:            0.0,
		RotZ:            0.0,
		AutoRotate:      true,
		AutoRotateSpeed: 1.8,
		StartTime:       time.Now(),
		CurrentCode:     code,
		NickState:       nickState,
		CodeState:       codeState,
		PinState:        pinState,
		ActiveInput:     2,
	}
}

func (l *LobbyView) SetToast(msg string) {
	l.ToastMsg = msg
	l.ToastTimer = 90 // ~3 seconds at 30 FPS
}

func (l *LobbyView) Update(dt float64) {
	if l.ToastTimer > 0 {
		l.ToastTimer--
		if l.ToastTimer == 0 {
			l.ToastMsg = ""
		}
	}

	if l.AutoRotate && !l.DragActive {
		l.RotY += l.AutoRotateSpeed * (dt / 33.3)
		if l.RotY >= 360.0 {
			l.RotY -= 360.0
		}
	}
}

func (l *LobbyView) Render(frame *terminal.Frame, area cell.Rect) {
	hl := layout.NewFlexLayout(layout.Horizontal, 0,
		layout.Percentage(50), // 3D Mic View
		layout.Percentage(50), // Settings Panel
	)
	splits := hl.Split(area)
	if len(splits) < 2 {
		return
	}

	l.render3DMic(frame, splits[0])
	l.renderControls(frame, splits[1])
}

// drawVersionTag writes the app version at the right end of a block's top border, when the
// block's title leaves room for it.
func drawVersionTag(frame *terminal.Frame, area cell.Rect, title string) {
	tag := " " + AppVersion + " "
	w := uint16(len([]rune(tag)))
	if area.Width < uint16(len([]rune(title)))+w+5 {
		return
	}
	x := area.X + area.Width - w - 2
	frame.Buffer.SetString(x, area.Y, tag, cell.Style{Fg: CurrentTheme().TextMuted, Bg: frame.Buffer.CellAt(x, area.Y).Style.Bg})
}

func (l *LobbyView) render3DMic(frame *terminal.Frame, area cell.Rect) {
	theme := CurrentTheme()
	block := widgets.Block{
		Title:         T(" 3D STUDIO MICROPHONE "),
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   cell.Style{Fg: theme.BorderFocused},
		Style:         cell.Style{Bg: theme.SurfaceBg},
	}
	frame.RenderWidget(block, area)
	innerArea := block.Inner(area)

	buf := frame.Buffer
	for y := innerArea.Y; y < innerArea.Y+innerArea.Height; y++ {
		for x := innerArea.X; x < innerArea.X+innerArea.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: cell.Style{Bg: theme.SurfaceBg}})
		}
	}

	if innerArea.Width < 4 || innerArea.Height < 4 {
		return
	}

	asciiWidget := widgets.Ascii3D{
		Model:                l.MicModel,
		Mode:                 widgets.ModeBraille,
		Scale:                l.Scale,
		XOffset:              0.0,
		YOffset:              0.0,
		CameraDistance:       4.8,
		FOV:                  60.0,
		RotX:                 l.RotX,
		RotY:                 l.RotY,
		RotZ:                 l.RotZ,
		CellAspect:           0.50,
		Time:                 time.Since(l.StartTime).Seconds(),
		LightDirection:       graphics.Vector3D{X: 1.2, Y: 1.5, Z: 1.8},
		EnvironmentIntensity: 0.6,
		Contrast:             1.25,
		EdgeContrast:         2.2,
		Exposure:             1.15,
		Roughness:            0.15,
		Ascii:                false,
		Colored:              true,
		Invert:               false,
		Color:                theme.Secondary,
		Highlight:            cell.NewColorRGB(255, 255, 255),
	}

	frame.RenderWidget(asciiWidget, innerArea)
}

func (l *LobbyView) renderControls(frame *terminal.Frame, area cell.Rect) {
	theme := CurrentTheme()
	mainTitle := T(" P2P ROOM & CONNECTION (CROC ENGINE) ")
	if IsCustomRelayActive(l.RelayURL) {
		if l.RelayOnline {
			mainTitle = T(" P2P ROOM & CONNECTION [CUSTOM RELAY: ONLINE - (R)] ")
		} else if l.RelayStatus == "Offline" {
			mainTitle = T(" P2P ROOM & CONNECTION [CUSTOM RELAY: OFFLINE (LAN ONLY) - (R)] ")
		} else if l.RelayStatus == "Connecting..." || l.RelayStatus == "Checking..." {
			mainTitle = T(" P2P ROOM & CONNECTION [CUSTOM RELAY: CONNECTING... - (R)] ")
		} else if l.RelayStatus != "" {
			mainTitle = Tf(" P2P ROOM & CONNECTION [CUSTOM RELAY: %s - (R)] ", strings.ToUpper(tr(l.RelayStatus)))
		} else {
			mainTitle = T(" P2P ROOM & CONNECTION [CUSTOM RELAY ACTIVE - (R)] ")
		}
	} else {
		if l.RelayOnline {
			mainTitle = T(" P2P ROOM & CONNECTION [RELAY: ONLINE - (R)] ")
		} else if l.RelayStatus == "Connecting..." || l.RelayStatus == "Checking..." {
			mainTitle = T(" P2P ROOM & CONNECTION [RELAY: CONNECTING... - (R)] ")
		} else if l.RelayStatus == "LAN Mode" {
			mainTitle = T(" P2P ROOM & CONNECTION [RELAY: LAN MODE - (R)] ")
		} else if l.RelayStatus == "Offline" {
			mainTitle = T(" P2P ROOM & CONNECTION [RELAY: OFFLINE (LAN ONLY) - (R)] ")
		}
	}
	mainBlock := widgets.Block{
		Title:         mainTitle,
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   cell.Style{Fg: theme.BorderFocused},
		Style:         cell.Style{Bg: theme.SurfaceBg},
	}
	frame.RenderWidget(mainBlock, area)
	drawVersionTag(frame, area, mainTitle)
	inner := mainBlock.Inner(area)

	buf := frame.Buffer
	for y := inner.Y; y < inner.Y+inner.Height; y++ {
		for x := inner.X; x < inner.X+inner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: cell.Style{Bg: theme.SurfaceBg}})
		}
	}

	vl := layout.NewFlexLayout(layout.Vertical, 0,
		layout.Fixed(4), // Nickname block
		layout.Fixed(7), // Host room block (Key + PIN + Buttons)
		layout.Fixed(6), // Join room block
		layout.Fixed(uint16(3+max(1, min(len(l.Servers), maxLobbyServers)))), // Servers block
		layout.Fill(), // Information block
	)
	vSplits := vl.Split(inner)
	if len(vSplits) < 5 {
		return
	}
	l.renderServers(frame, vSplits[3])
	vSplits = append(vSplits[:3], vSplits[4])

	nickArea := vSplits[0]
	hostArea := vSplits[1]
	joinArea := vSplits[2]

	unfocusedBorder := cell.Style{Fg: theme.Border}
	unfocusedBg := cell.Style{Bg: theme.SurfaceBg}
	// A card out of focus keeps a dim border, but its title is text to read:
	// in the border's colour it all but vanished on the dark themes.
	unfocusedTitle := cell.Style{Fg: theme.TextMuted}

	// 1. Nickname Block
	isNickFocused := (l.ActiveInput == 0)
	nickTitle := T(" [1] YOUR NICKNAME ")
	nickBorderStyle := unfocusedBorder
	nickBgStyle := unfocusedBg
	if isNickFocused {
		nickTitle = T(" ► [1] YOUR NICKNAME (FOCUSED - Type to Change) ◄ ")
		nickBorderStyle = cell.Style{
			Fg:       theme.Accent,
			Modifier: cell.ModifierBold,
		}
		nickBgStyle = cell.Style{Bg: theme.InputBg}
	}

	clickable(frame, nickArea, func(_ driver.MouseEvent) {
		l.ActiveInput = 0
	})

	nickTitleStyle := unfocusedTitle
	if isNickFocused {
		nickTitleStyle = nickBorderStyle
	}
	nickBlock := widgets.Block{
		Title:         nickTitle,
		TitleStyle:    nickTitleStyle,
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   nickBorderStyle,
		Style:         nickBgStyle,
	}
	frame.RenderWidget(nickBlock, nickArea)
	nickInner := nickBlock.Inner(nickArea)

	for y := nickInner.Y; y < nickInner.Y+nickInner.Height; y++ {
		for x := nickInner.X; x < nickInner.X+nickInner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: nickBgStyle})
		}
	}

	nickInput := widgets.TextInput{
		ID:          "nickname_input",
		State:       l.NickState,
		Placeholder: T("Enter your nickname..."),
		Focused:     isNickFocused,
	}
	renderTextInput(frame, nickInput, nickInner)

	// 2. Host Room Block
	isHostFocused := (l.ActiveInput == 2 || l.ActiveInput == 3)
	hostTitle := T(" [2] CREATE ROOM (YOU HOST) ")
	hostBorderStyle := unfocusedBorder
	hostBgStyle := unfocusedBg
	keyStyle := cell.Style{
		Fg: theme.TextMuted,
		Bg: theme.CardBg,
	}
	hostBtnStyle := cell.Style{
		Fg: theme.TextMuted,
		Bg: nickBgStyle.Bg,
	}

	if isHostFocused {
		hostTitle = T(" ► [2] CREATE ROOM (YOU HOST) [SELECTED] ◄ ")
		hostBorderStyle = cell.Style{
			Fg:       theme.Warning,
			Modifier: cell.ModifierBold,
		}
		hostBgStyle = cell.Style{Bg: theme.CardBg}
		keyStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Warning,
			Modifier: cell.ModifierBold,
		}
		hostBtnStyle = cell.Style{
			Fg:       theme.Accent,
			Bg:       hostBgStyle.Bg,
			Modifier: cell.ModifierBold,
		}
	}

	// Register card container click handler FIRST so child widgets take priority
	clickable(frame, hostArea, func(_ driver.MouseEvent) {
		if l.ActiveInput != 3 {
			l.ActiveInput = 2
		}
	})

	hostTitleStyle := unfocusedTitle
	if isHostFocused {
		hostTitleStyle = hostBorderStyle
	}
	hostBlock := widgets.Block{
		Title:         hostTitle,
		TitleStyle:    hostTitleStyle,
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   hostBorderStyle,
		Style:         hostBgStyle,
	}
	frame.RenderWidget(hostBlock, hostArea)
	hostInner := hostBlock.Inner(hostArea)

	for y := hostInner.Y; y < hostInner.Y+hostInner.Height; y++ {
		for x := hostInner.X; x < hostInner.X+hostInner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: hostBgStyle})
		}
	}

	codeLabel := T("Your Room Key (Share with Friends):")
	codeLabelStyle := cell.Style{Fg: theme.TextMuted, Bg: hostBgStyle.Bg}
	if isHostFocused {
		codeLabelStyle = cell.Style{Fg: theme.Text, Bg: hostBgStyle.Bg}
	}
	putClipped(buf, hostInner.X, hostInner.Y, int(hostInner.Width), codeLabel, codeLabelStyle)

	keyBoxStr := fmt.Sprintf("  [ %s ]  ", l.CurrentCode)
	keyW := putClipped(buf, hostInner.X+2, hostInner.Y+1, int(hostInner.Width)-2, keyBoxStr, keyStyle)

	clickable(frame, cell.NewRect(hostInner.X+2, hostInner.Y+1, uint16(keyW), 1), func(_ driver.MouseEvent) {
		l.ActiveInput = 2
		if l.OnCopyCode != nil {
			l.OnCopyCode(l.CurrentCode)
		}
	})

	// Room limit row: [−] n [+]
	limitStyle := cell.Style{Fg: theme.TextMuted, Bg: hostBgStyle.Bg}
	if isHostFocused {
		limitStyle = cell.Style{Fg: theme.Text, Bg: hostBgStyle.Bg}
	}
	lx := int(hostInner.X)
	for i, part := range []string{Tf("Max members: %d", l.RoomLimit), "  [−]", " [+]"} {
		w := putClipped(buf, uint16(lx), hostInner.Y+2, int(hostInner.X+hostInner.Width)-lx, part, limitStyle)
		if delta := [...]int{0, -1, 1}[i]; delta != 0 && w > 0 {
			clickable(frame, cell.NewRect(uint16(lx), hostInner.Y+2, uint16(w), 1), func(_ driver.MouseEvent) {
				l.ActiveInput = 2
				if l.OnRoomLimit != nil {
					l.OnRoomLimit(delta)
				}
			})
		}
		lx += w
	}

	// PIN Protection Checkbox row
	pinCheckStr := T("[ ] PIN Protected (4 Digits)")
	pinCheckStyle := cell.Style{Fg: theme.TextMuted, Bg: hostBgStyle.Bg}
	if l.IsPinProtected {
		pinCheckStr = T("[X] PIN Protected (4 Digits):")
		pinCheckStyle = cell.Style{
			Fg:       theme.Accent,
			Bg:       hostBgStyle.Bg,
			Modifier: cell.ModifierBold,
		}
	}
	pinW := putClipped(buf, hostInner.X, hostInner.Y+3, int(hostInner.Width), pinCheckStr, pinCheckStyle)
	clickable(frame, cell.NewRect(hostInner.X, hostInner.Y+3, uint16(pinW), 1), func(_ driver.MouseEvent) {
		l.IsPinProtected = !l.IsPinProtected
		if l.IsPinProtected {
			if l.PinState.Value() == "" {
				l.PinState.SetValue("1234")
			}
			l.ActiveInput = 3
		} else {
			l.PinState.SetValue("")
			l.ActiveInput = 2
		}
	})

	// The PIN field beside the checkbox, kept inside the card.
	if pinX := int(hostInner.X) + pinW + 1; l.IsPinProtected && pinX < int(hostInner.X+hostInner.Width) {
		pinInputRect := cell.Rect{
			X:      uint16(pinX),
			Y:      hostInner.Y + 3,
			Width:  uint16(min(8, int(hostInner.X+hostInner.Width)-pinX)),
			Height: 1,
		}
		pinInput := widgets.TextInput{
			ID:          "host_pin_input",
			State:       l.PinState,
			Placeholder: "1234",
			Focused:     l.ActiveInput == 3,
		}
		renderTextInput(frame, pinInput, pinInputRect)
		clickable(frame, pinInputRect, func(_ driver.MouseEvent) {
			l.ActiveInput = 3
		})
	}

	// The three actions on one row, apart by the widest separator that lets
	// all three fit; where none does, only the ones that fit whole are drawn.
	// They used to run over the card's right border.
	hostLabels := [...]string{T("[Enter] Open This Room"), T("[F2] Copy Code"), T("[F3] New Code")}
	hostActions := [...]func(){
		func() {
			if l.OnStartHost != nil {
				l.OnStartHost()
			}
		},
		func() {
			if l.OnCopyCode != nil {
				l.OnCopyCode(l.CurrentCode)
			}
		},
		func() {
			if l.OnNewCode != nil {
				l.OnNewCode()
			}
		},
	}
	sep := " · "
	for _, wide := range []string{"   •   ", "  •  "} {
		total := 2 * cell.StringWidth(wide)
		for _, lab := range hostLabels {
			total += cell.StringWidth(lab)
		}
		if total <= int(hostInner.Width) {
			sep = wide
			break
		}
	}
	bx, bEnd := int(hostInner.X), int(hostInner.X+hostInner.Width)
	for i, lab := range hostLabels {
		gap := 0
		if i > 0 {
			gap = cell.StringWidth(sep)
		}
		lw := cell.StringWidth(lab)
		if bx+gap+lw > bEnd {
			break
		}
		if gap > 0 {
			buf.SetString(uint16(bx), hostInner.Y+4, sep, hostBtnStyle)
			bx += gap
		}
		buf.SetString(uint16(bx), hostInner.Y+4, lab, hostBtnStyle)
		act := hostActions[i]
		clickable(frame, cell.NewRect(uint16(bx), hostInner.Y+4, uint16(lw), 1), func(_ driver.MouseEvent) {
			l.ActiveInput = 2
			act()
		})
		bx += lw
	}

	// 3. Join Room Block
	isJoinFocused := (l.ActiveInput == 1)
	joinTitle := T(" [3] JOIN EXISTING ROOM ")
	joinBorderStyle := unfocusedBorder
	joinBgStyle := unfocusedBg
	joinBtnStyle := cell.Style{
		Fg: theme.TextMuted,
		Bg: joinBgStyle.Bg,
	}

	if l.IsConnecting {
		joinTitle = Tf(" ► [3] CONNECTING TO ROOM (Verifying Host: %s) ◄ ", l.ConnectingTarget)
		joinBorderStyle = cell.Style{
			Fg:       theme.Warning,
			Modifier: cell.ModifierBold,
		}
		joinBgStyle = cell.Style{Bg: theme.CardBg}
		joinBtnStyle = cell.Style{
			Fg:       theme.Warning,
			Bg:       joinBgStyle.Bg,
			Modifier: cell.ModifierBold,
		}
	} else if isJoinFocused {
		joinTitle = T(" ► [3] JOIN EXISTING ROOM (FOCUSED - Paste with Ctrl+V) ◄ ")
		joinBorderStyle = cell.Style{
			Fg:       theme.Accent,
			Modifier: cell.ModifierBold,
		}
		joinBgStyle = cell.Style{Bg: theme.InputBg}
		joinBtnStyle = cell.Style{
			Fg:       theme.Accent,
			Bg:       joinBgStyle.Bg,
			Modifier: cell.ModifierBold,
		}
	}

	// Register card container click handler FIRST so input and buttons take priority
	clickable(frame, joinArea, func(_ driver.MouseEvent) {
		l.ActiveInput = 1
	})

	joinTitleStyle := unfocusedTitle
	if isJoinFocused || l.IsConnecting {
		joinTitleStyle = joinBorderStyle
	}
	joinBlock := widgets.Block{
		Title:         joinTitle,
		TitleStyle:    joinTitleStyle,
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   joinBorderStyle,
		Style:         joinBgStyle,
	}
	frame.RenderWidget(joinBlock, joinArea)
	joinInner := joinBlock.Inner(joinArea)

	for y := joinInner.Y; y < joinInner.Y+joinInner.Height; y++ {
		for x := joinInner.X; x < joinInner.X+joinInner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: joinBgStyle})
		}
	}

	joinLabel := T("Paste the Room Key from Your Friend (Ctrl+V):")
	if l.IsConnecting {
		joinLabel = T("Verifying room, searching host and establishing E2EE connection...")
	}
	joinLabelStyle := cell.Style{Fg: theme.TextMuted, Bg: joinBgStyle.Bg}
	if isJoinFocused || l.IsConnecting {
		joinLabelStyle = cell.Style{Fg: theme.Text, Bg: joinBgStyle.Bg}
	}
	putClipped(buf, joinInner.X, joinInner.Y, int(joinInner.Width), joinLabel, joinLabelStyle)

	joinInputRect := cell.Rect{
		X:      joinInner.X + 1,
		Y:      joinInner.Y + 1,
		Width:  joinInner.Width - 2,
		Height: 1,
	}

	codeInput := widgets.TextInput{
		ID:          "roomcode_input",
		State:       l.CodeState,
		Placeholder: T("e.g. 7492-neon-falcon (or 7492-neon-falcon:1234)"),
		Focused:     isJoinFocused,
	}
	renderTextInput(frame, codeInput, joinInputRect)

	joinBtns := T("[Enter] Connect to Room (Max: 4 Members)")
	if l.IsConnecting {
		joinBtns = T("⏳ [Wait] Connecting to host...   •   [Esc] Cancel")
	}
	putClipped(buf, joinInner.X, joinInner.Y+3, int(joinInner.Width), joinBtns, joinBtnStyle)

	clickable(frame, cell.NewRect(joinInner.X, joinInner.Y+3, joinInner.Width, 1), func(_ driver.MouseEvent) {
		l.ActiveInput = 1
		if l.IsConnecting {
			if l.OnCancelJoin != nil {
				l.OnCancelJoin()
			}
			return
		}
		cleanCode := NormalizeCode(l.CodeState.Value())
		if cleanCode != "" {
			if l.OnJoinRoom != nil {
				l.OnJoinRoom(cleanCode)
			}
		} else {
			l.SetToast(T("Please enter a room key to connect"))
		}
	})

	clickable(frame, joinInputRect, func(_ driver.MouseEvent) {
		l.ActiveInput = 1
	})

	// 4. Info and Help Block
	bottomArea := vSplits[3]
	botBlock := widgets.Block{
		Title:         T(" INFO & SHORTCUTS "),
		TitleStyle:    unfocusedTitle,
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   cell.Style{Fg: theme.Border},
		Style:         cell.Style{Bg: theme.SurfaceBg},
	}
	frame.RenderWidget(botBlock, bottomArea)
	botInner := botBlock.Inner(bottomArea)

	for y := botInner.Y; y < botInner.Y+botInner.Height; y++ {
		for x := botInner.X; x < botInner.X+botInner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: cell.Style{Bg: theme.SurfaceBg}})
		}
	}

	if l.ToastMsg != "" {
		toastStyle := cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Accent,
			Modifier: cell.ModifierBold,
		}
		putClipped(buf, botInner.X+1, botInner.Y, int(botInner.Width)-1, "  "+tr(l.ToastMsg)+"  ", toastStyle)
	} else {
		isCustom := IsCustomRelayActive(l.RelayURL)
		relayBtn := T("[ R : Relay & Security Settings ]")
		relayBtnStyle := cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.BorderFocused,
			Modifier: cell.ModifierBold,
		}
		if isCustom {
			relayBtn = T("[ R : Custom Relay Active ]")
			relayBtnStyle = cell.Style{
				Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
				Bg:       theme.Success,
				Modifier: cell.ModifierBold,
			}
		}

		relayW := putClipped(buf, botInner.X+1, botInner.Y, int(botInner.Width)-1, relayBtn, relayBtnStyle)
		clickable(frame, cell.NewRect(botInner.X+1, botInner.Y, uint16(relayW), 1), func(_ driver.MouseEvent) {
			if l.OnOpenRelayModal != nil {
				l.OnOpenRelayModal()
			}
		})

		testBtn := T("[ T : Audio / Mic Test ]")
		testBtnStyle := cell.Style{
			Fg:       theme.Text,
			Bg:       theme.InputBg,
			Modifier: cell.ModifierBold,
		}
		testShown, langShown := false, false
		testBtnX := botInner.X + 1 + uint16(len([]rune(relayBtn))) + 2
		if testBtnX+uint16(len([]rune(testBtn))) <= botInner.X+botInner.Width {
			testShown = true
			buf.SetString(testBtnX, botInner.Y, testBtn, testBtnStyle)
			clickable(frame, cell.NewRect(testBtnX, botInner.Y, uint16(len([]rune(testBtn))), 1), func(_ driver.MouseEvent) {
				if l.OnOpenTestModal != nil {
					l.OnOpenTestModal()
				}
			})

			langBtn := Tf("[ L : %s ]", i18n.Current().Name())
			langBtnX := testBtnX + uint16(len([]rune(testBtn))) + 2
			if langBtnX+uint16(len([]rune(langBtn))) <= botInner.X+botInner.Width {
				langShown = true
				buf.SetString(langBtnX, botInner.Y, langBtn, testBtnStyle)
				clickable(frame, cell.NewRect(langBtnX, botInner.Y, uint16(len([]rune(langBtn))), 1), func(_ driver.MouseEvent) {
					if l.OnCycleLanguage != nil {
						l.OnCycleLanguage()
					}
				})
			}
		}

		rowOffset := uint16(1)
		if botInner.Height > 3 {
			relayInfo := T("Active Relay: ") + l.RelayURL
			if l.RelayURL == "" {
				relayInfo = T("Active Relay: Official Public Server (Railway)")
			}
			putClipped(buf, botInner.X+1, botInner.Y+1, int(botInner.Width)-1, relayInfo, cell.Style{Fg: theme.TextMuted, Bg: theme.SurfaceBg})
			rowOffset = 2
		}

		// Only what the buttons above do not already say: R, T and L were
		// each written two or three times.
		helpLines := []string{
			T("• [Tab] Switch input field • [Enter] Open / Connect"),
			T("• [F2]/[C] Copy key • [F3]/[G] New key • [Esc] Exit"),
		}
		if !testShown {
			helpLines = append(helpLines, T("• [T] or [F4] Audio & Microphone Test (Click or press T)"))
		}
		if !langShown {
			helpLines = append(helpLines, T("• [L] Language"))
		}
		for i, h := range helpLines {
			lineY := botInner.Y + rowOffset + uint16(i)
			if lineY < botInner.Y+botInner.Height {
				lineStyle := cell.Style{Fg: theme.TextMuted, Bg: theme.SurfaceBg}
				putClipped(buf, botInner.X+1, lineY, int(botInner.Width)-1, h, lineStyle)
			}
		}
	}
}

// putClipped writes s at x, y within w columns and returns the columns used.
// Text that does not fit is cut and ends in "…" rather than running over the
// card's border.
func putClipped(buf *buffer.Buffer, x, y uint16, w int, s string, st cell.Style) int {
	if w <= 0 {
		return 0
	}
	if cell.StringWidth(s) <= w {
		return int(buf.SetStringWithin(x, y, s, st, uint16(w)))
	}
	n := int(buf.SetStringWithin(x, y, s, st, uint16(w-1)))
	buf.SetCell(x+uint16(n), y, cell.Cell{Content: '…', Style: st})
	return n + 1
}

// maxLobbyServers is how many servers the lobby lists; F6 to F10 open them.
const maxLobbyServers = 5

// renderServers draws the list of servers: a click (or F6 to F10) opens one, [x] takes it off
// the list, and the last row makes a new one or adds the key in the join field.
func (l *LobbyView) renderServers(frame *terminal.Frame, area cell.Rect) {
	theme := CurrentTheme()
	block := widgets.Block{
		Title:         T(" [4] SERVERS (KEEP MESSAGES & PICTURES) "),
		TitleStyle:    cell.Style{Fg: theme.TextMuted},
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   cell.Style{Fg: theme.Border},
		Style:         cell.Style{Bg: theme.SurfaceBg},
	}
	frame.RenderWidget(block, area)
	in := block.Inner(area)
	if in.Width < 10 || in.Height == 0 {
		return
	}
	buf := frame.Buffer
	text := cell.Style{Fg: theme.Text, Bg: theme.SurfaceBg}
	muted := cell.Style{Fg: theme.TextMuted, Bg: theme.SurfaceBg}
	button := cell.Style{Fg: theme.Accent, Bg: theme.SurfaceBg, Modifier: cell.ModifierBold}
	for y := in.Y; y < in.Y+in.Height; y++ {
		for x := in.X; x < in.X+in.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: muted})
		}
	}

	y := in.Y
	if len(l.Servers) == 0 {
		putClipped(buf, in.X+1, y, int(in.Width)-1, T("No servers yet: make one, or add a friend's key"), muted)
		y++
	}
	for i, s := range l.Servers {
		if i >= maxLobbyServers || y >= in.Y+in.Height-1 {
			break
		}
		remove := " [x]"
		w := int(in.Width) - 1 - len(remove)
		used := putClipped(buf, in.X+1, y, w, fmt.Sprintf("[F%d] ▸ %s", 6+i, s.Name), text)
		clickable(frame, cell.NewRect(in.X+1, y, uint16(max(used, 1)), 1), func(_ driver.MouseEvent) {
			if l.OnOpenServer != nil {
				l.OnOpenServer(s)
			}
		})
		rx := in.X + in.Width - uint16(len(remove))
		buf.SetString(rx, y, remove, cell.Style{Fg: theme.Danger, Bg: theme.SurfaceBg})
		clickable(frame, cell.NewRect(rx+1, y, 3, 1), func(_ driver.MouseEvent) {
			if l.OnRemoveServer != nil {
				l.OnRemoveServer(s)
			}
		})
		y++
	}

	x := in.X + 1
	for _, b := range []struct {
		label string
		do    func()
	}{
		{T("[+ New server]"), l.OnNewServer},
		{T("[+ Add the key from [3]]"), l.OnAddServer},
	} {
		if int(x-in.X) >= int(in.Width) {
			break
		}
		used := putClipped(buf, x, y, int(in.X+in.Width-x), b.label, button)
		do := b.do
		clickable(frame, cell.NewRect(x, y, uint16(used), 1), func(_ driver.MouseEvent) {
			if do != nil {
				do()
			}
		})
		x += uint16(used) + 2
	}
}
