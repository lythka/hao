// CoreMIDI packet lists: on arm64 each packet starts on a 4-byte boundary (the
// SDK's inline MIDIPacketNext rounds up, and CoreMIDI lays lists out that way);
// on x86_64 packets are packed. Checked here:
//   - a list filled by MIDIPacketListAdd, walked with MIDIPacketNext, and one
//     event merged into the packet of the same time;
//   - MIDIPacketListAdd refusing a packet that fits only when packed;
//   - lists sent with MIDISend and MIDIReceived through a virtual destination
//     and source to a read proc and a read block, which walk what CoreMIDI
//     delivers (the bytes received in order; the server may regroup packets).
// build: -framework CoreMIDI -framework CoreFoundation -Wno-deprecated-declarations
#include <stdio.h>
#include <string.h>
#include <unistd.h>
#include <CoreMIDI/CoreMIDI.h>

static const Byte notes[4][3] = {{0x90, 60, 100}, {0x80, 60, 0}, {0x90, 64, 90}, {0x80, 64, 0}};

typedef struct { volatile int n; Byte b[64]; } sink;
static void take(sink *s, const MIDIPacketList *pl)
{
    const MIDIPacket *q = &pl->packet[0];
    for (unsigned i = 0; i < pl->numPackets; i++) {
        for (unsigned k = 0; k < q->length && s->n < (int)sizeof s->b; k++) s->b[s->n++] = q->data[k];
        q = MIDIPacketNext(q);
    }
}
static void show(const char *what, sink *s, int want)
{
    for (int t = 0; t < 300 && s->n < want; t++) usleep(10000);
    printf("%s: %d bytes", what, s->n);
    for (int k = 0; k < s->n; k++) printf(" %02x", s->b[k]);
    printf("\n");
}
static void read_proc(const MIDIPacketList *pl, void *ref, void *src) { take(ref, pl); }

/* a list of the four notes, laid out by hand as the SDK's MIDIPacketNext walks it, at times 1..4 (past:
 * delivered at once, often in one list) */
static MIDIPacketList *build(Byte *buf)
{
    MIDIPacketList *pl = (MIDIPacketList *)buf;
    pl->numPackets = 4;
    MIDIPacket *p = &pl->packet[0];
    for (int i = 0; i < 4; i++) {
        p->timeStamp = (MIDITimeStamp)(i + 1);
        p->length = 3;
        memcpy(p->data, notes[i], 3);
        p = MIDIPacketNext(p);
    }
    return pl;
}

int main(void)
{
    setvbuf(stdout, 0, _IOLBF, 0);
    Byte buf[1024];
    memset(buf, 0xEE, sizeof buf);
    MIDIPacketList *pl = (MIDIPacketList *)buf;
    MIDIPacket *p = MIDIPacketListInit(pl);
    printf("init at %ld\n", (long)((Byte *)p - buf));
    for (int i = 0; i < 4; i++) {
        /* the last event has the time of the one before: it joins that packet */
        p = MIDIPacketListAdd(pl, sizeof buf, p, (MIDITimeStamp)(1000 * (i < 3 ? i + 1 : 3)), 3, notes[i]);
        printf("add %d at %ld\n", i, p ? (long)((Byte *)p - buf) : -1L);
    }
    const MIDIPacket *q = &pl->packet[0];
    for (unsigned i = 0; i < pl->numPackets; i++) {
        printf("packet %u at %ld time %llu len %u data", i, (long)((const Byte *)q - buf), (unsigned long long)q->timeStamp,
               q->length);
        for (unsigned k = 0; k < q->length; k++) printf(" %02x", q->data[k]);
        printf("\n");
        q = MIDIPacketNext(q);
    }
    printf("list bytes %ld, next byte %02x\n", (long)((const Byte *)q - buf), buf[(const Byte *)q - buf]);

    /* 43 bytes: three 3-byte packets fit packed (4 + 13 * 3), not aligned (4 + 16 * 2 + 13) */
    memset(buf, 0, sizeof buf);
    p = MIDIPacketListInit(pl);
    int added = 0;
    for (int i = 0; i < 4 && p; i++)
        if ((p = MIDIPacketListAdd(pl, 43, p, (MIDITimeStamp)(1000 * (i + 1)), 3, notes[i]))) added++;
    printf("43-byte list: %d added, numPackets %u\n", added, pl->numPackets);

    MIDIClientRef client = 0;
    OSStatus st = MIDIClientCreate(CFSTR("gap-midipacket"), NULL, NULL, &client);
    if (st) {
        printf("no MIDI client (%d)\n", (int)st);
        return 0;
    }
    static sink s1, s2, s3, s4;
    MIDIEndpointRef dest = 0, dest2 = 0, src = 0;
    MIDIPortRef out = 0, in = 0, in2 = 0;
    MIDIDestinationCreate(client, CFSTR("gap dest"), read_proc, &s1, &dest);
    MIDIDestinationCreateWithBlock(client, CFSTR("gap dest block"), &dest2, ^(const MIDIPacketList *l, void *c) { take(&s2, l); });
    MIDIOutputPortCreate(client, CFSTR("gap out"), &out);
    MIDISourceCreate(client, CFSTR("gap src"), &src);
    MIDIInputPortCreate(client, CFSTR("gap in"), read_proc, &s3, &in);
    MIDIInputPortCreateWithBlock(client, CFSTR("gap in block"), &in2, ^(const MIDIPacketList *l, void *c) { take(&s4, l); });
    MIDIPortConnectSource(in, src, NULL);
    MIDIPortConnectSource(in2, src, NULL);
    usleep(100000);

    printf("send %d\n", (int)MIDISend(out, dest, build(buf)));
    printf("send %d\n", (int)MIDISend(out, dest2, build(buf)));
    show("destination proc", &s1, 12);
    show("destination block", &s2, 12);
    printf("received %d\n", (int)MIDIReceived(src, build(buf)));
    show("input proc", &s3, 12);
    show("input block", &s4, 12);
    MIDIClientDispose(client);
    return 0;
}
