import unittest

import tile_memory

# The shape of 27.2 VectorKit's SinglePassRouteLine::singlePassRouteLine_fragment: constant 13 guards the imageblock,
# constant 0 guards framebuffer fetch.
MODULE = '''@_ZN6RibbonL16useFV2BlendLayerE = internal unnamed_addr addrspace(2) global i8 undef, align 1
@_ZN6Ribbon16useFV2BlendLayerE.MTL_FC_INIT_13_b = internal unnamed_addr addrspace(2) externally_initialized constant i8 undef, section "air.fc_initializer", align 1
@fetch.MTL_FC_INIT_0_b = internal unnamed_addr addrspace(2) externally_initialized constant i8 undef, section "air.fc_initializer", align 1
@__metal_implicit_fc_pred_0.18 = internal addrspace(2) global i8 0, align 1
@__metal_implicit_fc_pred_1.19 = internal addrspace(2) global i8 0, align 1

declare i8 @air.normalize_function_constant_predicate.i8(i8) local_unnamed_addr #0

define internal void @_GLOBAL__sub_I_Route.metal() #1 section "air.static_init" {
  %1 = load i8, i8 addrspace(2)* @_ZN6Ribbon16useFV2BlendLayerE.MTL_FC_INIT_13_b, align 1, !tbaa !43, !range !47
  store i8 %1, i8 addrspace(2)* @_ZN6RibbonL16useFV2BlendLayerE, align 1, !tbaa !43
  %2 = load i8, i8 addrspace(2)* @fetch.MTL_FC_INIT_0_b, align 1, !tbaa !43, !range !47
  %3 = tail call i8 @air.normalize_function_constant_predicate.i8(i8 %1) #6
  store i8 %3, i8 addrspace(2)* @__metal_implicit_fc_pred_0.18, align 1
  %4 = tail call i8 @air.normalize_function_constant_predicate.i8(i8 %2) #6
  store i8 %4, i8 addrspace(2)* @__metal_implicit_fc_pred_1.19, align 1
  ret void
}

!air.function_constants = !{!42}
!18 = !{!"air.function_constant", !19, !"air.imageblock_data", !"air.imageblock_data_size", i32 20}
!19 = !{i8 addrspace(2)* @__metal_implicit_fc_pred_0.18, !"bool", !"Ribbon::useFV2BlendLayer"}
!31 = !{i32 8, !"air.function_constant", !32, !"air.render_target", i32 0}
!32 = !{i8 addrspace(2)* @__metal_implicit_fc_pred_1.19, !"bool", !"fetch"}
!33 = !{i32 9, !"air.function_constant", !19, !"air.imageblock_data", !"air.imageblock_data_size", i32 20}
!42 = !{i8 addrspace(2)* @_ZN6Ribbon16useFV2BlendLayerE.MTL_FC_INIT_13_b, !"bool", !"Ribbon::useFV2BlendLayer", i32 13, i1 true}
'''


class TileMemoryTests(unittest.TestCase):
    def test_only_the_constant_that_guards_the_imageblock_is_fixed(self):
        fixed, report = tile_memory.rewrite(MODULE)
        self.assertEqual(report['constants'], ['Ribbon::useFV2BlendLayer'])
        changed = [(a, b) for a, b in zip(MODULE.split('\n'), fixed.split('\n'), strict=True) if a != b]
        self.assertEqual(len(changed), 1)
        self.assertIn('MTL_FC_INIT_13_b', changed[0][0])
        self.assertEqual(changed[0][1], '  %1 = and i8 0, 0')
        self.assertEqual(tile_memory.rewrite(fixed), (fixed, dict(constants=[])))

    def test_other_modules_are_untouched(self):
        fetch_only = '\n'.join(line for line in MODULE.split('\n') if 'imageblock' not in line)
        unguarded = MODULE.replace('!"air.function_constant", !19, !"air.imageblock_data"', '!"air.imageblock_data"')
        kernel = MODULE.replace('!"air.imageblock_data", !"air.imageblock_data_size"', '!"air.imageblock", !"explicit"')
        self.assertNotEqual(kernel, MODULE)
        for text in (fetch_only, unguarded, kernel):
            self.assertEqual(tile_memory.rewrite(text), (text, dict(constants=[])))

    def test_an_unknown_predicate_is_refused(self):
        for old, new in [
                ('!19 = !{i8 addrspace(2)* @__metal_implicit_fc_pred_0.18, !"bool"', '!19 = !{i32 1, !"bool"'),
                (' section "air.static_init"', ''),
                ('call i8 @air.normalize_function_constant_predicate.i8(i8 %1)', 'call i8 @other(i8 %1)'),
                ('load i8, i8 addrspace(2)* @_ZN6Ribbon16useFV2BlendLayerE.MTL_FC_INIT_13_b', 'load i8, i8 addrspace(2)* @x')]:
            with self.subTest(new=new), self.assertRaises(ValueError):
                self.assertIn(old, MODULE)
                tile_memory.rewrite(MODULE.replace(old, new, 1))


if __name__ == '__main__':
    unittest.main()
