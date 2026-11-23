/* OpenCore 1.0.5 revision-6 boot-entry ABI. Unused context and entry types are
 * opaque; no dependency on OpenCore's internal library implementations.
 * Derived from OcBootEntry.h, copyright 2021 Mike Beaton, BSD-3-Clause.
 * See ../NOTICE.md. Do not update the OpenCore pin without checking this ABI. */
typedef struct OC_PICKER_CONTEXT OC_PICKER_CONTEXT;
typedef struct OC_PICKER_ENTRY OC_PICKER_ENTRY;
typedef UINT16 APPLE_MODIFIER_MAP;
typedef UINT16 APPLE_KEY_CODE;
typedef struct {
  UINTN Revision;
  EFI_STATUS (EFIAPI *GetBootEntries)(OC_PICKER_CONTEXT *, EFI_HANDLE,
                                     OC_PICKER_ENTRY **, UINTN *);
  VOID (EFIAPI *FreeBootEntries)(OC_PICKER_ENTRY **, UINTN);
  CHAR8 *(EFIAPI *CheckHotKeys)(OC_PICKER_CONTEXT *, UINTN, APPLE_MODIFIER_MAP,
                               APPLE_KEY_CODE *);
} OC_BOOT_ENTRY_PROTOCOL;
#define OC_BOOT_ENTRY_PROTOCOL_REVISION 6
#define OC_BOOT_ENTRY_PROTOCOL_GUID \
  {0x8604716E, 0xADD4, 0x45B4, {0x84, 0x95, 0x08, 0xE3, 0x6D, 0x49, 0x7F, 0x4F}}
_Static_assert(sizeof(OC_BOOT_ENTRY_PROTOCOL) == 32, "x64 revision-6 ABI");
