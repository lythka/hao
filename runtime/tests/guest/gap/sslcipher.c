// SSLCipherSuite is uint16_t on arm64 macOS and uint32_t on x86_64
// (Security/CipherSuite.h). Native Secure Transport reads and writes the guest's
// 16-bit arrays as 32-bit ones. Checked: set and read back the enabled suites,
// a capacity smaller than the list, the supported list (its count, a known
// suite in it, the guard after the array) and the negotiated suite's out
// parameter before any handshake.
// build: -framework Security
#include <stdio.h>
#include <Security/SecureTransport.h>
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
int main(void) {
    SSLContextRef c = SSLCreateContext(NULL, kSSLClientSide, kSSLStreamType);
    SSLCipherSuite want[3] = {TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256, TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
                              TLS_RSA_WITH_AES_128_CBC_SHA};
    printf("set %d\n", (int)SSLSetEnabledCiphers(c, want, 3));
    struct { SSLCipherSuite s[4]; unsigned guard; } e = {{0}, 0xA5A5A5A5u};
    size_t n = 4;
    OSStatus st = SSLGetEnabledCiphers(c, e.s, &n);
    printf("get %d count %zu %04x %04x %04x %04x guard %x\n", (int)st, n, e.s[0], e.s[1], e.s[2], e.s[3], e.guard);
    struct { SSLCipherSuite s[2]; unsigned guard; } f = {{0}, 0xA5A5A5A5u};
    n = 2;
    st = SSLGetEnabledCiphers(c, f.s, &n);
    printf("short get %d count %zu %04x %04x guard %x\n", (int)st, n, f.s[0], f.s[1], f.guard);
    size_t ns = 0;
    SSLGetNumberSupportedCiphers(c, &ns);
    struct { SSLCipherSuite s[256]; unsigned guard; } g = {{0}, 0xA5A5A5A5u};
    n = 256;
    st = SSLGetSupportedCiphers(c, g.s, &n);
    int known = 0;
    for (size_t i = 0; i < n && i < 256; i++) known |= g.s[i] == TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256;
    printf("supported %d count matches %d known %d guard %x\n", (int)st, n == ns, known, g.guard);
    struct { SSLCipherSuite s; SSLCipherSuite next; unsigned guard; } one = {0x1234, 0x5678, 0xA5A5A5A5u};
    st = SSLGetNegotiatedCipher(c, &one.s);
    printf("negotiated %d next %04x guard %x\n", (int)st, one.next, one.guard);
    return 0;
}
