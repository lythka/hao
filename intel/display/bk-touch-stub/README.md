# bk-touch-stub

Builds `/usr/lib/libbk_touch_stub.dylib` (`release/build/build bk-touch-stub`), chained onto
`/usr/lib/windowserver_filter.dylib` by `patches/intel/golden-gate-bk-touch-stub.patch.json`.

macOS 27 System Settings and ExtensionKit view services connect to
`com.apple.backboard.TouchDeliveryObservationService` (`BKTouchDeliveryObservation`). Tahoe 26's
non-Metal `WindowServer` does not register that listener; this stub registers an in-process
`BSServiceConnectionListener` inside `WindowServer` so ExtensionKit settings panes remain live.
