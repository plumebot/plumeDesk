package host

// KeyInfo maps a W3C KeyboardEvent.code to a Windows virtual key code.
type KeyInfo struct {
	VK       uint16
	Extended bool
}

var w3cKeyMap = map[string]KeyInfo{
	// Letters
	"KeyA": {VK: 0x41}, "KeyB": {VK: 0x42}, "KeyC": {VK: 0x43}, "KeyD": {VK: 0x44},
	"KeyE": {VK: 0x45}, "KeyF": {VK: 0x46}, "KeyG": {VK: 0x47}, "KeyH": {VK: 0x48},
	"KeyI": {VK: 0x49}, "KeyJ": {VK: 0x4A}, "KeyK": {VK: 0x4B}, "KeyL": {VK: 0x4C},
	"KeyM": {VK: 0x4D}, "KeyN": {VK: 0x4E}, "KeyO": {VK: 0x4F}, "KeyP": {VK: 0x50},
	"KeyQ": {VK: 0x51}, "KeyR": {VK: 0x52}, "KeyS": {VK: 0x53}, "KeyT": {VK: 0x54},
	"KeyU": {VK: 0x55}, "KeyV": {VK: 0x56}, "KeyW": {VK: 0x57}, "KeyX": {VK: 0x58},
	"KeyY": {VK: 0x59}, "KeyZ": {VK: 0x5A},

	// Digits
	"Digit0": {VK: 0x30}, "Digit1": {VK: 0x31}, "Digit2": {VK: 0x32}, "Digit3": {VK: 0x33},
	"Digit4": {VK: 0x34}, "Digit5": {VK: 0x35}, "Digit6": {VK: 0x36}, "Digit7": {VK: 0x37},
	"Digit8": {VK: 0x38}, "Digit9": {VK: 0x39},

	// Function keys
	"F1": {VK: 0x70}, "F2": {VK: 0x71}, "F3": {VK: 0x72}, "F4": {VK: 0x73},
	"F5": {VK: 0x74}, "F6": {VK: 0x75}, "F7": {VK: 0x76}, "F8": {VK: 0x77},
	"F9": {VK: 0x78}, "F10": {VK: 0x79}, "F11": {VK: 0x7A}, "F12": {VK: 0x7B},

	// Control & whitespace
	"Escape":    {VK: 0x1B},
	"Tab":       {VK: 0x09},
	"CapsLock":  {VK: 0x14},
	"Space":     {VK: 0x20},
	"Enter":     {VK: 0x0D},
	"Backspace": {VK: 0x08},

	// Modifiers
	"ShiftLeft":    {VK: 0xA0},
	"ShiftRight":   {VK: 0xA1},
	"ControlLeft":  {VK: 0xA2},
	"ControlRight": {VK: 0xA3, Extended: true},
	"AltLeft":      {VK: 0xA4},
	"AltRight":     {VK: 0xA5, Extended: true},
	"MetaLeft":     {VK: 0x5B, Extended: true},
	"MetaRight":    {VK: 0x5C, Extended: true},
	"ContextMenu":  {VK: 0x5D, Extended: true},

	// Navigation (extended keys)
	"Insert":     {VK: 0x2D, Extended: true},
	"Delete":     {VK: 0x2E, Extended: true},
	"Home":       {VK: 0x24, Extended: true},
	"End":        {VK: 0x23, Extended: true},
	"PageUp":     {VK: 0x21, Extended: true},
	"PageDown":   {VK: 0x22, Extended: true},
	"ArrowLeft":  {VK: 0x25, Extended: true},
	"ArrowUp":    {VK: 0x26, Extended: true},
	"ArrowRight": {VK: 0x27, Extended: true},
	"ArrowDown":  {VK: 0x28, Extended: true},

	// Punctuation
	"Backquote":    {VK: 0xC0},
	"Minus":        {VK: 0xBD},
	"Equal":        {VK: 0xBB},
	"BracketLeft":  {VK: 0xDB},
	"BracketRight": {VK: 0xDD},
	"Backslash":    {VK: 0xDC},
	"Semicolon":    {VK: 0xBA},
	"Quote":        {VK: 0xDE},
	"Comma":        {VK: 0xBC},
	"Period":       {VK: 0xBE},
	"Slash":        {VK: 0xBF},

	// Numpad
	"NumLock":        {VK: 0x90, Extended: true},
	"Numpad0":        {VK: 0x60}, "Numpad1": {VK: 0x61}, "Numpad2": {VK: 0x62},
	"Numpad3":        {VK: 0x63}, "Numpad4": {VK: 0x64}, "Numpad5": {VK: 0x65},
	"Numpad6":        {VK: 0x66}, "Numpad7": {VK: 0x67}, "Numpad8": {VK: 0x68},
	"Numpad9":        {VK: 0x69},
	"NumpadMultiply": {VK: 0x6A},
	"NumpadAdd":      {VK: 0x6B},
	"NumpadSubtract": {VK: 0x6D},
	"NumpadDecimal":  {VK: 0x6E},
	"NumpadDivide":   {VK: 0x6F, Extended: true},
	"NumpadEnter":    {VK: 0x0D, Extended: true},

	// Misc
	"PrintScreen": {VK: 0x2C, Extended: true},
	"ScrollLock":  {VK: 0x91},
	"Pause":       {VK: 0x13},
}

// LookupVK resolves a W3C KeyboardEvent.code to a Windows VK + extended flag.
func LookupVK(code string) (KeyInfo, bool) {
	k, ok := w3cKeyMap[code]
	return k, ok
}
