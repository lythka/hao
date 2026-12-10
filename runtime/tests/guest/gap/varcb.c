// A native library calls a guest variadic function: libxml2 calls the
// xmlGenericErrorFunc handler void (*)(void *ctx, const char *msg, ...) with
// format arguments. The arm64 callee reads variadic arguments from the stack;
// the x86_64 caller passes them in registers. The functions that take such a
// handler are in src/gen/varcb_gen.inc (callbacks.c): the handler gets an entry
// that moves the variadic arguments the format names to the guest's stack
// slots. xmlSchemaSetParserErrors takes two handlers (error and warning).
// build: -I$SDK/usr/include/libxml2 -lxml2
#include <stdio.h>
#include <stdarg.h>
#include <string.h>
#include <libxml/parser.h>
#include <libxml/xmlschemas.h>
static char got[4096];
static void handler(void *ctx, const char *msg, ...) {
    va_list ap; va_start(ap, msg);
    char line[512]; vsnprintf(line, sizeof line, msg, ap); va_end(ap);
    if (strlen(got) + strlen(line) < sizeof got) strcat(got, line);
}
int main(void) {
    xmlSetGenericErrorFunc((void *)0x1234, handler);
    xmlDocPtr d = xmlReadMemory("<a><b></a>", 10, "fixture.xml", 0, 0);
    printf("parsed %d\n", d != 0);
    printf("names the file %d and the line %d\n", strstr(got, "fixture.xml") != 0, strstr(got, ":1:") != 0);
    got[0] = 0;
    static const char xsd[] = "<xs:schema xmlns:xs='http://www.w3.org/2001/XMLSchema'><xs:element name='e' type='nosuch'/></xs:schema>";
    xmlSchemaParserCtxtPtr pc = xmlSchemaNewMemParserCtxt(xsd, sizeof xsd - 1);
    xmlSchemaSetParserErrors(pc, (xmlSchemaValidityErrorFunc)handler, (xmlSchemaValidityWarningFunc)handler, (void *)0x1234);
    xmlSchemaPtr sch = xmlSchemaParse(pc);
    printf("schema %d names the type %d\n", sch != 0, strstr(got, "nosuch") != 0);
    return 0;
}
