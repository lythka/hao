/* A startup message for the installer. No boot selection or disk access.
 * Built against OpenCore 1.0.5's revision-6 boot-entry protocol. */
#include <Uefi.h>
#include "OcEntryAbi.h"

static EFI_SYSTEM_TABLE *System;
static BOOLEAN Shown;

static CHAR8 *EFIAPI Loading(OC_PICKER_CONTEXT *Context, UINTN Count,
                           APPLE_MODIFIER_MAP Modifiers, APPLE_KEY_CODE *Keys) {
  (void)Context; (void)Count; (void)Modifiers; (void)Keys;
  /* OpenCore calls this after installing its text renderer, even with no key
   * held. Returning NULL preserves its normal boot and Escape-key handling. */
  if (!Shown && System->ConOut != NULL) {
    Shown = TRUE;
    System->ConOut->SetAttribute(System->ConOut, EFI_LIGHTGRAY | EFI_BACKGROUND_BLACK);
    System->ConOut->ClearScreen(System->ConOut);
    System->ConOut->OutputString(System->ConOut,
      L"\r\n  hao installer\r\n\r\n  Starting the installer. Please wait...\r\n"
      L"  This can take a few minutes.\r\n");
  }
  return NULL;
}

static OC_BOOT_ENTRY_PROTOCOL Entry = {
  OC_BOOT_ENTRY_PROTOCOL_REVISION, NULL, NULL, Loading
};
static EFI_GUID Guid = OC_BOOT_ENTRY_PROTOCOL_GUID;

EFI_STATUS EFIAPI EfiMain(EFI_HANDLE Image, EFI_SYSTEM_TABLE *Table) {
  System = Table;
  return Table->BootServices->InstallProtocolInterface(
    &Image, &Guid, EFI_NATIVE_INTERFACE, &Entry);
}
