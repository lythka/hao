/* hao-netboot: nothing on the screen. iPXE's EFI text and framebuffer consoles are left out; its output (the
 * embedded script's errors included) goes to the syslog console, which embedded.ipxe points at the NetBoot server
 * (netboot-server.py logs UDP 514 as "IPXE <ip>: ..."). Copied over src/config/local/console.h by build-ipxe.sh.
 */
#undef CONSOLE_EFI
#undef CONSOLE_FRAMEBUFFER
