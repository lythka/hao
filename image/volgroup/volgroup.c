/* volgroup: put two volumes of one APFS container into one volume group, System first, then Data.
 * usage: volgroup CONTAINER SYSTEM-INDEX DATA-INDEX     (volgroup disk7 2 3)
 * Prints the group's UUID, which is Data's. It makes the one call that diskutil has no working form of
 * (addVolume -groupWith fails with -69624 on macOS 26 and 27), APFSContainerVolumeGroupAdd of Apple's APFS.framework,
 * and checks nothing about the volumes: the caller does, before and after. Needs root.
 * exit status: 0 done, 1 the call failed, 2 usage, 3 this macOS does not have the call */
#include <CoreFoundation/CoreFoundation.h>
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef int32_t (*group_add)(const char *container, CFArrayRef indices, unsigned char uuid[16]);

static int number(const char *text, int8_t *out) {
  if (!*text || strlen(text) > 3 || strspn(text, "0123456789") != strlen(text)) return 0;
  int n = atoi(text);
  *out = (int8_t)n;
  return n >= 1 && n <= 127;
}

int main(int argc, char **argv) {
  int8_t index[2];
  if (argc != 4 || strncmp(argv[1], "disk", 4) || !argv[1][4] || strlen(argv[1]) > 12 ||
      strspn(argv[1] + 4, "0123456789") != strlen(argv[1] + 4) || !number(argv[2], &index[0]) ||
      !number(argv[3], &index[1]) || index[0] == index[1]) {
    fprintf(stderr, "usage: volgroup CONTAINER SYSTEM-INDEX DATA-INDEX\n");
    return 2;
  }
  void *apfs = dlopen("/System/Library/PrivateFrameworks/APFS.framework/APFS", RTLD_LAZY);
  group_add add = apfs ? (group_add)dlsym(apfs, "APFSContainerVolumeGroupAdd") : NULL;
  if (!add) {
    fprintf(stderr, "volgroup: this macOS does not have APFSContainerVolumeGroupAdd: %s\n", dlerror());
    return 3;
  }
  CFNumberRef numbers[2];
  for (int i = 0; i < 2; i++)
    if (!(numbers[i] = CFNumberCreate(NULL, kCFNumberSInt8Type, &index[i]))) return 1;
  CFArrayRef pair = CFArrayCreate(NULL, (const void **)numbers, 2, &kCFTypeArrayCallBacks);
  if (!pair) return 1;
  unsigned char u[16] = {0};
  int32_t status = add(argv[1], pair, u);
  if (status) {
    fprintf(stderr, "volgroup: APFSContainerVolumeGroupAdd failed: %#x\n", (unsigned)status);
    return 1;
  }
  for (int i = 0; i < 16; i++) printf("%s%02X", i == 4 || i == 6 || i == 8 || i == 10 ? "-" : "", u[i]);
  printf("\n");
  return 0;
}
