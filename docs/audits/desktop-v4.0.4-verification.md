# O.R.C.A. Desktop 4.0.4 Verification

- Check version metadata and both documentation languages with the desktop release tests.
- Windows preview with a fresh, isolated WebView2 profile and synthetic conversation: 1621 × 947 logical pixels at 150% scaling; 263 px navigation and 264 px overview. Also check 1240, 960 and 800 px layouts.
- Verify History opens from the header. Open archived chats from Settings and its menu. Archive a synthetic conversation, restore it, and reopen the original text. Confirm two primary sidebar actions with the monitor open and closed.
- Verify a suggested next message has opacity 0.36, Tab inserts editable text without sending, normal text and the regular placeholder have opacity 1. No live model is required for this UI test.
- Repeat the Windows checks on the signed payload. Verify the two published download sources and the stable manifest. Native builds on other platforms do not constitute manual device testing.
