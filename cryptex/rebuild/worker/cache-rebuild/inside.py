"""inside.py MAKE ARGS...: runs the cache builder's `make` with the places where its phases begin marked.

The builder is a pinned artifact (row shared_cache_builder) and is not changed. This file is loaded into its process
first and puts a wrapper around the functions a phase begins with; a wrapper prints one line and calls the function:

    @hao {"ev": "phase", "name": "emit", "at": "start"}

Nothing the builder computes passes through here. A builder that announces its phases itself (dyld_rebuild/phases.py,
with HAO_EVENTS set) is run as it is.
"""
import json
import os
import runpy
import sys


def say(name):
    print('@hao ' + json.dumps(dict(ev='phase', name=name, at='start')), flush=True)


def begins(name, function):
    def wrapper(*args, **kwargs):
        say(name)
        return function(*args, **kwargs)
    return wrapper


def in_turn(names, function):
    """The first call begins NAMES[0], the second NAMES[1]; later calls begin nothing."""
    left = list(names)

    def wrapper(*args, **kwargs):
        if left:
            say(left.pop(0))
        return function(*args, **kwargs)
    return wrapper


def named(function):
    """run_assembly._run(out, NAME, tool, ...): the phase is the step's own name."""
    def wrapper(out, name, *args, **kwargs):
        say(name)
        return function(out, name, *args, **kwargs)
    return wrapper


class Subprocess:
    """producer.py's `subprocess`: the family is written from its first `cp` on."""

    def __init__(self, module):
        self.module, self.said = module, False

    def __getattr__(self, name):
        return getattr(self.module, name)

    def run(self, command, *args, **kwargs):
        if not self.said and command and command[0] == 'cp':
            self.said = True
            say('write-family')
        return self.module.run(command, *args, **kwargs)


def mark():
    from dyld_rebuild import disk_guard, producer, run_assembly, swift_conformance, witness_runtime
    witness_runtime.prepare = begins('runtime-toolchain', witness_runtime.prepare)
    producer.prepare_inputs = begins('read-cache', producer.prepare_inputs)
    producer.prepare_producer = begins('prepare', producer.prepare_producer)
    producer.prepare_metadata = begins('metadata', producer.prepare_metadata)
    producer.prepare_patch = begins('patch-tables', producer.prepare_patch)
    # emit, tables, bootstrap, package, assemble; and in producer.py headers, cached-finalize, program-finalize
    run_assembly._run = producer._run = named(run_assembly._run)
    swift_conformance.regenerate = begins('swift-conformance', swift_conformance.regenerate)
    producer.collect_program_inputs = in_turn(('program-inputs', 'final-program-inputs'), producer.collect_program_inputs)
    producer.loader = begins('loader-serializer', producer.loader)
    serialize = producer.serialize
    cached = ['cached-loaders', 'final-cached-loaders']

    def serialized(*args, programs=False, **kwargs):
        if programs:
            say('programs')
        elif cached:
            say(cached.pop(0))
        return serialize(*args, programs=programs, **kwargs)
    producer.serialize = serialized
    producer.CandidateFamily = in_turn(('sidecars',), producer.CandidateFamily)
    producer.subprocess = Subprocess(producer.subprocess)
    disk_guard.remove_intermediates = begins('clean-up', disk_guard.remove_intermediates)


def main():
    make = sys.argv[1]
    sys.argv = sys.argv[1:]
    source = os.path.join(os.path.dirname(os.path.realpath(make)), 'src')
    sys.path.insert(0, source)      # as make does itself
    if not os.path.isfile(os.path.join(source, 'dyld_rebuild', 'phases.py')):
        mark()
    runpy.run_path(make, run_name='__main__')


if __name__ == '__main__':
    main()
