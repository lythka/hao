"""swift-filter is fail-closed: only records with their own passing replay result are kept (MD-18)."""
import hashlib
import json
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild.swift_filter import EvidenceError, filter_catalog as _filter_catalog, replaced_images


def digest(catalog):
    return hashlib.sha256(json.dumps(catalog, sort_keys=True).encode()).hexdigest()


def filter_catalog(catalog, layout, lines, catalog_sha256=None):
    """The filter, given the hash of the catalog file (the JSON the layout was made from)."""
    return _filter_catalog(catalog, layout, lines, catalog_sha256 or digest(catalog))


def fixture():
    """Records a, b (b refers to a), c; witness w (refers to c). Layout order a, b, c, w."""
    records = [dict(id='a', key=[]), dict(id='b', key=[dict(owned='a')]), dict(id='c', key=[])]
    witnesses = [dict(id='w', key=[dict(owned='c')])]
    catalog = dict(kind='swift-value-catalog', records=records, witnesses=witnesses)
    layout = dict(catalog_sha256=digest(catalog),
                  records=[dict(id='a', kind='metadata'), dict(id='b', kind='metadata'),
                           dict(id='c', kind='metadata'), dict(id='w', kind='protocol-witness')])
    return catalog, layout


def line(**fields):
    return json.dumps(fields)


PASS = [line(record=0, direct=True, ordinary=None), line(record=1, direct=True, ordinary=None),
        line(record=2, direct=True, ordinary=None),
        line(record=3, direct=True, ordinary=True, ordinary_valid=True, ordinary_source='catalog', ordinary_record=3)]


def footer(failures=0):
    return line(complete=True, failures=failures)


class FilterTests(unittest.TestCase):
    def test_all_passing_is_kept_and_passed(self):
        catalog, layout = fixture()
        out, report = filter_catalog(catalog, layout, PASS + [footer()])
        self.assertEqual(report['stage'], 'passed')
        self.assertEqual((report['records'], report['witnesses']), (3, 1))

    def test_identity_failure_drops_the_record_and_its_dependents(self):
        catalog, layout = fixture()
        lines = [PASS[0].replace('true', 'false', 1), line(identity_failure=0, phase='metadata')] + PASS[1:] + [footer(1)]
        out, report = filter_catalog(catalog, layout, lines)
        self.assertEqual(report['stage'], 'rejected')
        self.assertEqual(report['rejected'], {'identity_failure': ['a']})
        self.assertEqual(report['dependents'], ['b'])

    def test_a_record_of_a_replaced_image_is_left_out_with_its_users(self):
        catalog, layout = fixture()
        metal, uuid = next(row for row in replaced_images() if row[0].endswith('/Metal'))
        reference = dict(image=metal, image_uuid=uuid, segment='__DATA_DIRTY', section='__objc_data', offset=0, executable=False)
        catalog['records'][0]['key'] = [reference]
        layout['catalog_sha256'] = digest(catalog)
        out, report = filter_catalog(catalog, layout, PASS + [footer()])
        self.assertEqual((report['stage'], report['rejected'], report['dependents']), ('rejected', {'replaced_image': ['a']}, ['b']))
        self.assertEqual([r['id'] for r in out['records']], ['c'])
        # another build of the image is not the one the family lacks
        catalog['records'][0]['key'] = [dict(reference, image_uuid='0' * 32)]
        layout['catalog_sha256'] = digest(catalog)
        self.assertEqual(filter_catalog(catalog, layout, PASS + [footer()])[1]['stage'], 'passed')

    def test_every_replaced_image_is_a_reviewed_provider(self):
        providers = Path(__file__).resolve().parents[4] / 'patches/golden-gate-shared-cache/src/providers.txt'
        reviewed = {'/' + line.split(None, 1)[1].strip() for line in providers.read_text().splitlines() if line.startswith('R ')}
        self.assertTrue(replaced_images())
        self.assertLessEqual({image for image, _ in replaced_images()}, reviewed)

    def class_fixture(self):
        catalog, layout = fixture()
        layout['records'][2]['abi_family'] = 'generic-class'          # c is a generic class record
        return catalog, layout

    def test_class_record_passes_only_with_its_class_check(self):
        catalog, layout = self.class_fixture()
        check = line(class_check=2, native=True, objc=True)
        out, report = filter_catalog(catalog, layout, PASS + [check, line(complete=True, failures=0, class_failures=0)])
        self.assertEqual(report['stage'], 'passed')
        for lines, footer_failures in (([], None),                                          # no check (old replay)
                                       ([line(class_check=2, native=False, objc=False, reason='x')], 1),
                                       ([line(class_check=2, native=True, objc=False, reason='y')], 1)):
            with self.subTest(lines=lines):
                tail = line(complete=True, failures=0, **({} if footer_failures is None else
                                                           dict(class_failures=footer_failures)))
                out, report = filter_catalog(catalog, layout, PASS + lines + [tail])
                self.assertEqual(report['rejected'], {'class_check': ['c']})
                self.assertEqual(report['dependents'], ['w'])                # the witness refers to c

    def test_class_evidence_must_match_the_layout_and_the_footer(self):
        catalog, layout = self.class_fixture()
        for lines, tail in (([line(class_check=0, native=True, objc=True)], line(complete=True, failures=0)),
                            ([line(class_check=2, native=True, objc=True)] * 2, line(complete=True, failures=0)),
                            ([line(class_check=2, native=False, objc=False)], line(complete=True, failures=0,
                                                                                  class_failures=0))):
            with self.subTest(lines=lines), self.assertRaises(EvidenceError):
                filter_catalog(catalog, layout, PASS + lines + [tail])

    def test_empty_replay_is_refused(self):
        catalog, layout = fixture()
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, [])

    def test_footer_alone_keeps_nothing(self):
        catalog, layout = fixture()
        out, report = filter_catalog(catalog, layout, [footer()])
        self.assertEqual(report['rejected'], {'no_result': ['a', 'b', 'c', 'w']})
        self.assertEqual((report['records'], report['witnesses']), (0, 0))

    def test_not_direct_without_identity_failure_is_rejected(self):
        catalog, layout = fixture()
        lines = [line(record=0, direct=False, ordinary=None)] + PASS[1:] + [footer(1)]
        out, report = filter_catalog(catalog, layout, lines)
        self.assertEqual(report['rejected'], {'not_direct': ['a']})
        self.assertNotIn('b', [r['id'] for r in out['records']])

    def test_uncovered_witness_is_rejected(self):
        catalog, layout = fixture()
        lines = PASS[:3] + [line(record=3, direct=True, ordinary=False, ordinary_valid=True, ordinary_source='runtime',
                                 ordinary_record=None), footer()]
        out, report = filter_catalog(catalog, layout, lines)
        self.assertEqual(report['rejected'], {'uncovered': ['w']})
        self.assertEqual(report['witnesses'], 0)

    def test_replay_that_stopped_early_is_refused(self):
        catalog, layout = fixture()
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS)

    def test_index_outside_the_layout_is_refused(self):
        catalog, layout = fixture()
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [line(record=9, direct=True), footer()])

    def test_layout_of_another_catalog_is_refused(self):
        catalog, layout = fixture()
        layout['records'][2]['id'] = 'x'
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [footer()])

    def test_failed_check_with_a_direct_result_is_rejected_and_counted_once(self):
        catalog, layout = fixture()
        # A name or state check failed after a direct identity match: two lines, one failed record.
        lines = [PASS[0], line(identity_failure=2, phase='name'), line(identity_failure=2, phase='tuple'),
                 PASS[1], PASS[2], PASS[3], footer(1)]
        out, report = filter_catalog(catalog, layout, lines)
        self.assertEqual(report['rejected'], {'identity_failure': ['c']})
        self.assertEqual(report['witnesses'], 0)          # w refers to c

    def test_invalid_ordinary_witness_is_counted(self):
        catalog, layout = fixture()
        for source in ('catalog', 'runtime'):
            lines = PASS[:3] + [line(record=3, direct=True, ordinary=False, ordinary_valid=False,
                                     ordinary_source=source, ordinary_record=None), footer(1)]
            out, report = filter_catalog(catalog, layout, lines)
            self.assertEqual(report['rejected'], {'ordinary_invalid': ['w']})

    def test_failed_policy_check_is_refused(self):
        catalog, layout = fixture()
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [line(complete=True, failures=0, policy_failures=1)])

    def test_footer_failure_count_must_match_the_results(self):
        catalog, layout = fixture()
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [footer(2)])


class BindingTests(unittest.TestCase):
    def test_changed_payload_under_the_same_ids_is_refused(self):
        catalog, layout = fixture()
        catalog['records'][2]['data'] = 'ff'          # same ids, other bytes than the layout was made from
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [footer()])

    def test_layout_naming_no_catalog_is_refused(self):
        catalog, layout = fixture()
        del layout['catalog_sha256']
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [footer()])

    def test_duplicate_catalog_ids_are_refused(self):
        catalog, layout = fixture()
        catalog['records'].append(dict(id='c', key=['other']))
        layout['catalog_sha256'] = digest(catalog)
        with self.assertRaises(EvidenceError):
            filter_catalog(catalog, layout, PASS + [footer()])


def partitions():
    """The fixture's catalog replayed in two process platforms: macos holds a and b; maccatalyst holds c and w (a
    Catalyst-only type and its witness) and also a, which it refers to (a replay registers what its records point
    at). Same allocation (address, size)."""
    catalog, layout = fixture()
    common = dict(catalog_sha256=layout['catalog_sha256'], address=4096, size=64)
    macos = dict(common, partition=dict(platform='macos'), records=layout['records'][:2])
    catalyst = dict(common, partition=dict(platform='maccatalyst'),
                    records=[layout['records'][0], layout['records'][2], layout['records'][3]])
    mac_lines = PASS[:2] + [footer()]
    cat_lines = [PASS[0], line(record=1, direct=True, ordinary=None),
                 line(record=2, direct=True, ordinary=True, ordinary_valid=True, ordinary_source='catalog',
                      ordinary_record=2), footer()]
    return catalog, (macos, mac_lines), (catalyst, cat_lines)


class PartitionTests(unittest.TestCase):
    def run_filter(self, catalog, first, *rest):
        return filter_catalog_parts(catalog, first, rest)

    def test_two_platforms_passing_keep_everything(self):
        catalog, mac, cat = partitions()
        out, report = self.run_filter(catalog, mac, cat)
        self.assertEqual(report['stage'], 'passed')
        self.assertEqual((report['records'], report['witnesses']), (3, 1))
        self.assertEqual(report['partitions'], dict(macos=2, maccatalyst=3))

    def test_a_record_must_pass_in_every_partition_holding_it(self):
        catalog, mac, cat = partitions()
        layout, lines = cat
        lines = [line(record=0, direct=False, ordinary=None)] + lines[1:-1] + [footer(1)]
        out, report = self.run_filter(catalog, mac, (layout, lines))
        self.assertEqual(report['rejected'], {'not_direct': ['a']})      # passed in macos, failed in maccatalyst
        self.assertEqual(report['dependents'], ['b'])
        self.assertEqual([r['id'] for r in out['records']], ['c'])

    def test_each_partition_is_judged_as_a_whole_replay(self):
        catalog, mac, cat = partitions()
        with self.assertRaises(EvidenceError):
            self.run_filter(catalog, mac, (cat[0], cat[1][:-1]))         # the Catalyst replay stopped early
        with self.assertRaises(EvidenceError):
            self.run_filter(catalog, mac, (cat[0], cat[1][:-1] + [footer(1)]))   # footer disagrees

    def test_partitions_must_hold_exactly_the_catalog(self):
        catalog, mac, cat = partitions()
        with self.assertRaises(EvidenceError):
            self.run_filter(catalog, mac)                    # c and w have no replay
        layout = dict(cat[0], records=cat[0]['records'] + [dict(id='x', kind='metadata')])
        with self.assertRaises(EvidenceError):
            self.run_filter(catalog, mac, (layout, cat[1]))

    def test_partitions_name_distinct_platforms_of_one_allocation(self):
        catalog, mac, cat = partitions()
        for change in (dict(partition=dict(platform='macos')), dict(partition=None), dict(address=8192),
                       dict(catalog_sha256='0' * 64)):
            with self.subTest(change=change), self.assertRaises(EvidenceError):
                self.run_filter(catalog, mac, (dict(cat[0], **change), cat[1]))

    def test_command_takes_partitions(self):
        import tempfile
        from dyld_rebuild.swift_filter import main
        catalog, mac, cat = partitions()
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            raw = json.dumps(catalog).encode()
            (root / 'catalog.json').write_bytes(raw)
            files = []
            for name, (layout, lines) in (('mac', mac), ('cat', cat)):
                layout = dict(layout, catalog_sha256=hashlib.sha256(raw).hexdigest())
                (root / f'{name}.json').write_text(json.dumps(layout))
                (root / f'{name}.jsonl').write_text('\n'.join(lines) + '\n')
                files += [root / f'{name}.json', root / f'{name}.jsonl']
            self.assertEqual(main([str(root / 'catalog.json'), str(files[0]), str(files[1]), str(root / 'out'),
                                   '--partition', str(files[2]), str(files[3])]), 0)
            report = json.loads((root / 'out/dropped.json').read_text())
            self.assertEqual((report['stage'], report['records'], report['witnesses']), ('passed', 3, 1))
            self.assertEqual(main([str(root / 'catalog.json'), str(files[0]), str(files[1]), str(root / 'out2')]), 2)


def filter_catalog_parts(catalog, first, rest):
    return _filter_catalog(catalog, first[0], first[1], digest(catalog), list(rest))


if __name__ == '__main__':
    unittest.main()
