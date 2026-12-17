//go:build gui && darwin

package app

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework AppKit
#import <AppKit/AppKit.h>

// lamStyleWindow makes the native window light or dark with the app's theme.
static void lamStyleWindow(uintptr_t viewRef, int dark) {
	dispatch_async(dispatch_get_main_queue(), ^{
		NSView *view = (__bridge NSView *)(void *)viewRef;
		NSWindow *w = view.window;
		if (w == nil) return;
		w.appearance = [NSAppearance appearanceNamed:dark ? NSAppearanceNameDarkAqua : NSAppearanceNameAqua];
	});
}

static CGFloat lamBarHeight = 40, lamButtonsX = 16;

// lamPlaceButtons shows the close, minimize and zoom buttons, which an
// undecorated Gio window hides, and centres them in a bar as tall as lam's
// top row: the bar that holds them is made that tall, and they are moved in
// it; the bar is only as wide as the buttons. AppKit lays the title bar out again on a resize or a change of key
// window, so this runs again after those.
static void lamPlaceButtons(NSWindow *w) {
	NSButton *b[3] = {
		[w standardWindowButton:NSWindowCloseButton],
		[w standardWindowButton:NSWindowMiniaturizeButton],
		[w standardWindowButton:NSWindowZoomButton],
	};
	if (b[0] == nil || b[1] == nil || b[2] == nil) return;
	for (int i = 0; i < 3; i++) b[i].hidden = NO;
	if (w.styleMask & NSWindowStyleMaskFullScreen) return; // AppKit shows them in the menu bar there
	NSView *bar = b[0].superview.superview;
	if (bar == nil) return;
	CGFloat gap = NSMinX(b[1].frame) - NSMinX(b[0].frame);
	if (gap <= 0) gap = 20;
	// The bar covers the buttons only, so a click anywhere else in the top row
	// reaches lam's own buttons under it.
	NSRect r = bar.frame;
	r.origin.x = 0;
	r.size.width = lamButtonsX + 2 * gap + NSWidth(b[2].frame) + 6;
	r.size.height = lamBarHeight;
	r.origin.y = NSHeight(w.frame) - lamBarHeight;
	bar.frame = r;
	CGFloat y = (NSHeight(b[0].superview.bounds) - NSHeight(b[0].frame)) / 2;
	for (int i = 0; i < 3; i++) [b[i] setFrameOrigin:NSMakePoint(lamButtonsX + i * gap, y)];
}

static void lamWindowButtons(uintptr_t viewRef, double barHeight, double x) {
	dispatch_async(dispatch_get_main_queue(), ^{
		NSView *view = (__bridge NSView *)(void *)viewRef;
		NSWindow *w = view.window;
		if (w == nil) return;
		lamBarHeight = barHeight;
		lamButtonsX = x;
		lamPlaceButtons(w);
		static NSMutableSet *watched;
		if (watched == nil) watched = [NSMutableSet set];
		NSValue *key = [NSValue valueWithNonretainedObject:w];
		if ([watched containsObject:key]) return;
		[watched addObject:key];
		if (w.screen != nil && !(w.styleMask & NSWindowStyleMaskFullScreen)) {
			[w setFrame:w.screen.visibleFrame display:YES];
			lamPlaceButtons(w);
		}
		NSArray *names = @[NSWindowDidResizeNotification, NSWindowDidEndLiveResizeNotification,
			NSWindowDidExitFullScreenNotification, NSWindowDidBecomeKeyNotification,
			NSWindowDidResignKeyNotification, NSWindowDidChangeBackingPropertiesNotification];
		for (NSNotificationName name in names) {
			[[NSNotificationCenter defaultCenter] addObserverForName:name object:w queue:nil usingBlock:^(NSNotification *n) {
				NSWindow *win = n.object;
				lamPlaceButtons(win);
				dispatch_async(dispatch_get_main_queue(), ^{ lamPlaceButtons(win); }); // after AppKit's own layout
			}];
		}
	});
}
*/
import "C"

import (
	"gioui.org/app"
	"gioui.org/io/event"
)

// macButtonsW is the room the window's three buttons take at the left of the
// top row, margin included.
const macButtonsW = 84

// nativeWindow is the macOS window's view, to style its title bar.
type nativeWindow struct {
	nsView uintptr
}

func (g *guiApp) platformEvent(e event.Event) {
	if v, ok := e.(app.AppKitViewEvent); ok {
		g.nsView = v.View
		g.styleWindow()
		g.placeWindowButtons()
		startNativeNotifications()
	}
}

// styleWindow makes the native window follow the theme.
func (g *guiApp) styleWindow() {
	if g.nsView == 0 {
		return
	}
	dark := C.int(1)
	if !g.th.Dark {
		dark = 0
	}
	C.lamStyleWindow(C.uintptr_t(g.nsView), dark)
}

// placeWindowButtons puts the close, minimize and zoom buttons in the top row
// of the sidebar, centred in it.
func (g *guiApp) placeWindowButtons() {
	if g.nsView == 0 {
		return
	}
	C.lamWindowButtons(C.uintptr_t(g.nsView), C.double(g.th.HeaderH), 18)
}
