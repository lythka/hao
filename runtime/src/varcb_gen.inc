/* Generated from the macOS SDK 27.2 (26B118):
 * native C functions that take a pointer to a variadic function: callbacks.c cb_api rows, sorted. callback_sig
 * is the callback's arm64 encoding, then "." and its format family and argument index (from the type's
 * format attribute); callback_arg the arm64 integer argument slot of the pointer, callback_more a mask of
 * further slots with a callback of the same type.
 * The generator is not part of this repository. Stamp: include/hao/gen_stamp.h. Do not edit.
 */
#if HAO_GEN_FORMAT != 1
#error "varcb_gen.inc is table format 1: include hao/gen_stamp.h first"
#endif
    {"_xmlRelaxNGSetParserErrors", {}, .callback_sig = "v^v*.p1", .callback_arg = 1, .callback_more = 0x4},
    {"_xmlRelaxNGSetValidErrors", {}, .callback_sig = "v^v*.p1", .callback_arg = 1, .callback_more = 0x4},
    {"_xmlSchemaSetParserErrors", {}, .callback_sig = "v^v*.p1", .callback_arg = 1, .callback_more = 0x4},
    {"_xmlSchemaSetValidErrors", {}, .callback_sig = "v^v*.p1", .callback_arg = 1, .callback_more = 0x4},
    {"_xmlSetGenericErrorFunc", {}, .callback_sig = "v^v*.p1", .callback_arg = 1},
    {"_xmlThrDefSetGenericErrorFunc", {}, .callback_sig = "v^v*.p1", .callback_arg = 1},
