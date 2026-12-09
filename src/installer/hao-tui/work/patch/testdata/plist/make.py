#!/usr/bin/env python3.14
"""Writes the property lists plist_test.go compares with: each value as Python's plistlib writes it, XML and binary,
keys in the order given. Run in this folder after changing a case; the files are committed."""
import datetime
import plistlib

D = datetime.datetime
CASES = {
    'scalars': {'zeta': 'last comes first', 'alpha': 1, 'neg': -5, 'big': 1 << 40, 'huge': (1 << 64) - 1, 'edge': 1 << 63,
                'small': 255, 'word': 65535, 'long': 1 << 32, 'yes': True, 'no': False, 'pi': 3.14159, 'one': 1.0,
                'tiny': 1e-05, 'large': 1e16, 'mid': 123456789012345.0, 'frac': 0.1, 'nzero': -0.0, 'exp': 1.5e+300,
                'when': D(2026, 12, 8, 17, 50, 3), 'old': D(1999, 1, 2, 3, 4, 5)},
    'strings': {'plain': 'text', 'empty': '', 'amp': 'a & b < c > d "q" \'s\'', 'tab': 'a\tb\nc', 'cr': 'a\r\nb\rc',
                'uni': 'Zoë 日本語 \U0001F600', 'kéy': 'v', 'long': 'x' * 300, 'fifteen': 'y' * 15,
                'spaces': '  padded  '},
    'data': {'none': b'', 'short': b'\x00\x01\x02', 'line': bytes(range(57)), 'more': bytes(range(256)) * 3,
             'deep': {'a': {'b': {'c': {'d': {'e': {'f': {'g': {'h': bytes(range(200))}}}}}}}}},
    'containers': {'empty_dict': {}, 'empty_list': [], 'list': [1, 'two', 3.0, True, [], {}, [[1, 2], [3]]],
                   'fifteen': list(range(15)), 'same': ['again', 'again', 1, 1, 1.0, True, True, b'd', b'd'],
                   'dicts': [{'BundlePath': 'Lilu.kext', 'Enabled': True}, {'BundlePath': 'Other.kext', 'Enabled': False}]},
    'many': {'k%03d' % i: {'index': i, 'name': 'item %d' % i, 'on': i % 2 == 0} for i in range(120)},
    'top_list': ['a', {'b': 1}],
    'top_string': 'only a string',
}
for name, value in CASES.items():
    for fmt, ext in ((plistlib.FMT_XML, 'xml'), (plistlib.FMT_BINARY, 'bin')):
        with open('%s.%s' % (name, ext), 'wb') as f:
            f.write(plistlib.dumps(value, fmt=fmt, sort_keys=False))
# One value used twice: a binary list read by plistlib keeps it one object, and writes it once again.
shared = {'x': 1}
with open('shared.bin', 'wb') as f:
    f.write(plistlib.dumps({'a': shared, 'b': shared, 'c': [shared, {'x': 1}]}, fmt=plistlib.FMT_BINARY, sort_keys=False))
