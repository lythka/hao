/* Generated from macOS 27.2.1 (26B131):
 * the arm64e cache C208F2EB29B03D9EBA5645FD90E37B16 and the x86_64 cache 262FA161F25B34F2B18BC7ED4369D620:
 * native Objective-C methods whose integer argument or result is an enum with different arm64 and
 * x86_64 values (TARGET_ABI_USES_IOS_VALUES): {owner class, selector, slot, kind}. Kind 1 is
 * NSTextAlignment, kind 2 NSImageResizingMode; slot 0 is the result, else the ARM argument register.
 * A row applies to its owner and every subclass. The comment after a row says why it is listed:
 * sdk = declared with the enum in the SDK; typed = the value reaches a typed enum sink in the x86_64
 * code; consts = the two caches compare it against constants that differ by the enum mapping;
 * measured = native set and read on both architectures pass the value through unconverted;
 * catalyst = in Mac Catalyst images only.
 * The generator is not part of this repository. Stamp: include/hao/gen_stamp.h. Do not edit.
 */
#if HAO_GEN_FORMAT != 1
#error "enumabi_gen.inc is table format 1: include hao/gen_stamp.h first"
#endif
#ifndef ENUMABI
#define ENUMABI(owner, selector, slot, kind)
#endif
ENUMABI("_MKUILabel", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("_MKUILabel", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("_UICollectionTableIndexOverlaySelectionViewCollectionViewCell", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("_UICollectionTableIndexOverlaySelectionViewCollectionViewCell", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("_UIDatePickerCompactDateLabel", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("_UIDatePickerCompactDateLabel", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("_UIDatePickerLinkedLabel", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("_UIDatePickerLinkedLabel", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("AKAppleIDAuthenticationiCloudPrefPaneViewController", "_textAlignment", 0, 1) /* typed */
ENUMABI("AMSUICommonLabel", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("AMSUICommonLabel", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("AMSUICommonTextView", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("AMSUICommonTextView", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("ASCUILabel", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("ASCUILabel", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("BKUIFingerprintEnrollBuddyClientAdapterView", "bodyTextAlignment", 0, 1) /* typed */
ENUMABI("BSUIPartialStylingLabelView", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("BSUIPartialStylingLabelView", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("CalUIHyperlinkTextView", "defaultAlignment", 0, 1) /* typed */
ENUMABI("CalUIHyperlinkTextView", "initWithFont:alignment:", 3, 1) /* typed */
ENUMABI("CalUIHyperlinkTextView", "setDefaultAlignment:", 2, 1) /* typed */
ENUMABI("CalUIMiniMonthViewFormatter", "monthNameTextAlignment", 0, 1) /* typed */
ENUMABI("CalUIMiniMonthViewFormatter", "weekNumbersHorizontalAlignment", 0, 1) /* typed */
ENUMABI("CalUIMiniMonthViewFormatter", "weekdayTextAlignment", 0, 1) /* typed */
ENUMABI("CKTranscriptLegibilityLabel", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("CKTranscriptLegibilityLabel", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("FI_TListCellView", "setTitleAlignment:", 2, 1) /* typed+measured */
ENUMABI("FI_TPropertyTitleBubbleViewController", "setTextAlignment:", 2, 1) /* typed */
ENUMABI("FI_TPropertyTitleBubbleViewController", "textAlignment", 0, 1) /* typed */
ENUMABI("FUFlightInfoView", "addDateTimeAttributesToString:striked:alignment:", 4, 1) /* typed */
ENUMABI("HULegibilityLabel", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("MKMultiPartLabel", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("MKMultiPartLabel", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("MPRouteLabel", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("MPRouteLabel", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("MUExpandingLabel", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("MUExpandingLabel", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("NSCell", "alignment", 0, 1) /* sdk */
ENUMABI("NSCell", "setAlignment:", 2, 1) /* sdk */
ENUMABI("NSControl", "alignment", 0, 1) /* sdk+measured */
ENUMABI("NSControl", "setAlignment:", 2, 1) /* sdk+measured */
ENUMABI("NSForm", "setTextAlignment:", 2, 1) /* sdk */
ENUMABI("NSForm", "setTitleAlignment:", 2, 1) /* sdk */
ENUMABI("NSFormCell", "setTitleAlignment:", 2, 1) /* sdk */
ENUMABI("NSFormCell", "titleAlignment", 0, 1) /* sdk */
ENUMABI("NSImage", "resizingMode", 0, 2) /* sdk */
ENUMABI("NSImage", "setResizingMode:", 2, 2) /* sdk */
ENUMABI("NSMutableAttributedString", "allStringSetAlignment:", 2, 1) /* typed */
ENUMABI("NSMutableAttributedString", "setAlignment:range:", 2, 1) /* sdk */
ENUMABI("NSMutableParagraphStyle", "setAlignment:", 2, 1) /* sdk */
ENUMABI("NSParagraphStyle", "alignment", 0, 1) /* sdk */
ENUMABI("NSSegmentedControl", "alignmentForSegment:", 0, 1) /* sdk */
ENUMABI("NSSegmentedControl", "setAlignment:forSegment:", 2, 1) /* sdk */
ENUMABI("NSString", "drawInRect:withFont:lineBreakMode:alignment:", 4, 1) /* sdk */
ENUMABI("NSText", "alignment", 0, 1) /* sdk */
ENUMABI("NSText", "setAlignment:", 2, 1) /* sdk */
ENUMABI("NSTextField", "setTextAlignment:", 2, 1) /* typed */
ENUMABI("NSTextField", "textAlignment", 0, 1) /* typed */
ENUMABI("NSTextTab", "alignment", 0, 1) /* sdk */
ENUMABI("NSTextTab", "initWithTextAlignment:location:options:", 2, 1) /* sdk */
ENUMABI("NSTextView", "setAlignment:range:", 2, 1) /* sdk */
ENUMABI("NUErrorView", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("NUErrorView", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("NUNewsFeedTitleViewStyler", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("OBPrivacyLinkButton", "textAlignment", 0, 1) /* typed */
ENUMABI("OBTemplateView", "bodyTextAlignment", 0, 1) /* typed */
ENUMABI("OBTemplateView", "setBodyTextAlignment:", 2, 1) /* typed */
ENUMABI("OKWidgetTextView", "alignment", 0, 1) /* typed */
ENUMABI("OKWidgetTextView", "setAlignment:", 2, 1) /* typed */
ENUMABI("OKWidgetTextView", "setSettingTextAlignment:", 2, 1) /* typed */
ENUMABI("OKWidgetTextView", "settingTextAlignment", 0, 1) /* typed */
ENUMABI("PDFAKAnnotationAdaptor", "_syncQuadding:", 2, 1) /* typed */
ENUMABI("PDFAnnotation", "alignment", 0, 1) /* sdk */
ENUMABI("PDFAnnotation", "setAlignment:", 2, 1) /* sdk+consts */
ENUMABI("PKPassField", "textAlignment", 0, 1) /* typed */
ENUMABI("PKPassFieldTemplate", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("PUPickerBannerView", "_alignment", 0, 1) /* typed catalyst */
ENUMABI("PUPickerBannerView", "_setAlignment:", 2, 1) /* typed catalyst */
ENUMABI("PXLabel", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("PXLabel", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("PXLabelSpec", "setTextAlignment:", 2, 1) /* typed */
ENUMABI("PXLabelSpec", "textAlignment", 0, 1) /* typed */
ENUMABI("PXNavigationTitleView", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("PXNavigationTitleView", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("PXTextBannerView", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("PXTextBannerView", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("QLPreviewTitleCell", "setTextAlignment:", 2, 1) /* typed */
ENUMABI("QLPreviewTitleCell", "textAlignment", 0, 1) /* typed */
ENUMABI("RTTUIUtilities", "textAlignmentForMe:", 0, 1) /* typed */
ENUMABI("SiriUITitledSectionHeaderView", "initWithFrame:alignment:", 2, 1) /* typed */
ENUMABI("TUICandidateGroupHeader", "setAlignment:", 2, 1) /* typed catalyst */
ENUMABI("TUIKTConversationPaneController", "_setAtributedTextWithLink:text:alignment:linkID:linkText:", 4, 1) /* typed */
ENUMABI("UIButtonMacVisualElement", "setAlignment:", 2, 1) /* typed catalyst */
ENUMABI("UICollectionViewTableLayoutAttributes", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("UICollectionViewTableLayoutAttributes", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("UIDatePickerContentView", "setTitleAlignment:", 2, 1) /* typed catalyst */
ENUMABI("UIDatePickerContentView", "titleAlignment", 0, 1) /* typed catalyst */
ENUMABI("UIImage", "resizableImage::", 3, 2) /* typed catalyst */
ENUMABI("UIImage", "resizableImageWithCapInsets:resizingMode:", 2, 2) /* sdk catalyst */
ENUMABI("UIImage", "resizingMode", 0, 2) /* sdk catalyst */
ENUMABI("UIInterfaceAction", "titleAlignment", 0, 1) /* typed catalyst */
ENUMABI("UILabel", "setTextAlignment:", 2, 1) /* sdk catalyst */
ENUMABI("UILabel", "textAlignment", 0, 1) /* sdk catalyst */
ENUMABI("UISimpleTextPrintFormatter", "setTextAlignment:", 2, 1) /* sdk */
ENUMABI("UISimpleTextPrintFormatter", "textAlignment", 0, 1) /* sdk */
ENUMABI("UITableViewCell", "setTextAlignment:", 2, 1) /* sdk catalyst */
ENUMABI("UITableViewCell", "textAlignment", 0, 1) /* sdk catalyst */
ENUMABI("UITableViewHeaderFooterView", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("UITableViewHeaderFooterView", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("UITextField", "_setOverridePlaceholder:alignment:", 3, 1) /* typed catalyst */
ENUMABI("UITextField", "_suffixLabelTextAlignment", 0, 1) /* typed catalyst */
ENUMABI("UITextField", "setTextAlignment:", 2, 1) /* sdk catalyst */
ENUMABI("UITextField", "textAlignment", 0, 1) /* sdk catalyst */
ENUMABI("UITextFormattingViewControllerChangeValue", "textAlignment", 0, 1) /* sdk catalyst */
ENUMABI("UITextView", "_setOverridePlaceholder:alignment:", 3, 1) /* typed catalyst */
ENUMABI("UITextView", "setTextAlignment:", 2, 1) /* sdk catalyst */
ENUMABI("UITextView", "textAlignment", 0, 1) /* sdk catalyst */
ENUMABI("UXLabel", "setTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("UXLabel", "textAlignment", 0, 1) /* typed+measured */
ENUMABI("UXTableViewCell", "_detailTextAlignment", 0, 1) /* typed */
ENUMABI("VTUIPagedLabel", "setAlignment:", 2, 1) /* typed+measured */
ENUMABI("VUILabel", "setVuiTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("VUILabel", "vuiTextAlignment", 0, 1) /* typed+measured */
ENUMABI("VUITextView", "setVuiTextAlignment:", 2, 1) /* typed+measured */
ENUMABI("VUITextView", "vuiTextAlignment", 0, 1) /* typed+measured */
ENUMABI("WFContactField", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("WFContactField", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("WFSlotTemplateTextStorage", "contentsTextAlignment", 0, 1) /* typed */
ENUMABI("WFSlotTemplateView", "textAlignment", 0, 1) /* typed */
ENUMABI("WFTagField", "setTextAlignment:", 2, 1) /* typed catalyst */
ENUMABI("WFTagField", "textAlignment", 0, 1) /* typed catalyst */
ENUMABI("WKDataListSuggestionsControl", "textAlignment", 0, 1) /* typed catalyst */

/* Exported C functions: {symbol without its leading underscore, the ARM argument register of the
 * value (x0-x7, counting integer arguments only) or -1 for the result, kind}. */
#ifndef ENUMABI_FN
#define ENUMABI_FN(symbol, slot, kind)
#endif
ENUMABI_FN("NSTextAlignmentFromCTTextAlignment", -1, 1) /* sdk */
ENUMABI_FN("NSTextAlignmentToCTTextAlignment", 0, 1) /* sdk */
