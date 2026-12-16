; A threadgroup bool LLVM's global optimizer gave the type i1 (CMImaging's tgValid has this form): 27's toolchain's
; output for the kernel below, with the threadgroup global as i1. The Intel backend cannot select the 1-bit store.
;   kernel void tg_flag(device uint *o, uint i [[thread_position_in_grid]], uint l [[thread_index_in_threadgroup]]) {
;     threadgroup bool seen; if (l == 0) seen = false; barrier; if (o[i] == 7) seen = true; barrier; o[i] = seen ? 1 : 2; }
source_filename = "tg_bool.metal"
target datalayout = "e-p:64:64:64-i1:8:8-i8:8:8-i16:16:16-i32:32:32-i64:64:64-f32:32:32-f64:64:64-v16:16:16-v24:32:32-v32:32:32-v48:64:64-v64:64:64-v96:128:128-v128:128:128-v192:256:256-v256:256:256-v512:512:512-v1024:1024:1024-n8:16:32"
target triple = "air64_v29-apple-macosx27.2.0"

@_ZZ7tg_flagPU9MTLdevicejjjE4seen = internal unnamed_addr addrspace(3) global i1 false, align 1

; Function Attrs: convergent mustprogress nounwind willreturn
define void @tg_flag(i32 addrspace(1)* nocapture noundef "air-buffer-no-alias" %0, i32 noundef %1, i32 noundef %2) local_unnamed_addr #0 {
  %4 = icmp eq i32 %2, 0
  br i1 %4, label %5, label %6

5:                                                ; preds = %3
  store i1 false, i1 addrspace(3)* @_ZZ7tg_flagPU9MTLdevicejjjE4seen, align 1, !tbaa !22
  br label %6

6:                                                ; preds = %5, %3
  tail call void @air.wg.barrier(i32 2, i32 5, i32 1) #2
  %7 = zext i32 %1 to i64
  %8 = getelementptr inbounds i32, i32 addrspace(1)* %0, i64 %7
  %9 = load i32, i32 addrspace(1)* %8, align 4, !tbaa !26, !alias.scope !28
  %10 = icmp eq i32 %9, 7
  br i1 %10, label %11, label %12

11:                                               ; preds = %6
  store i1 true, i1 addrspace(3)* @_ZZ7tg_flagPU9MTLdevicejjjE4seen, align 1, !tbaa !22
  br label %12

12:                                               ; preds = %11, %6
  tail call void @air.wg.barrier(i32 2, i32 5, i32 1) #2
  %13 = load i1, i1 addrspace(3)* @_ZZ7tg_flagPU9MTLdevicejjjE4seen, align 1
  %14 = xor i1 %13, true
  %15 = select i1 %14, i32 2, i32 1
  store i32 %15, i32 addrspace(1)* %8, align 4, !tbaa !26, !alias.scope !28
  ret void
}

; Function Attrs: convergent mustprogress nounwind willreturn
declare void @air.wg.barrier(i32, i32, i32) local_unnamed_addr #1

attributes #0 = { convergent mustprogress nounwind willreturn "approx-func-fp-math"="true" "frame-pointer"="all" "min-legal-vector-width"="0" "no-builtins" "no-infs-fp-math"="true" "no-nans-fp-math"="true" "no-signed-zeros-fp-math"="true" "no-trapping-math"="true" "stack-protector-buffer-size"="8" "unsafe-fp-math"="true" }
attributes #1 = { convergent mustprogress nounwind willreturn }
attributes #2 = { convergent nounwind willreturn }

!llvm.module.flags = !{!0, !1, !2, !3, !4, !5, !6, !7, !8}
!air.kernel = !{!9}
!air.compile_options = !{!15, !16, !17}
!llvm.ident = !{!18}
!air.version = !{!19}
!air.language_version = !{!20}
!air.source_file_name = !{!21}

!0 = !{i32 2, !"SDK Version", [2 x i32] [i32 27, i32 2]}
!1 = !{i32 1, !"wchar_size", i32 4}
!2 = !{i32 7, !"frame-pointer", i32 2}
!3 = !{i32 7, !"air.max_device_buffers", i32 31}
!4 = !{i32 7, !"air.max_constant_buffers", i32 31}
!5 = !{i32 7, !"air.max_threadgroup_buffers", i32 31}
!6 = !{i32 7, !"air.max_textures", i32 128}
!7 = !{i32 7, !"air.max_read_write_textures", i32 8}
!8 = !{i32 7, !"air.max_samplers", i32 16}
!9 = !{void (i32 addrspace(1)*, i32, i32)* @tg_flag, !10, !11}
!10 = !{}
!11 = !{!12, !13, !14}
!12 = !{i32 0, !"air.buffer", !"air.location_index", i32 0, i32 1, !"air.read_write", !"air.address_space", i32 1, !"air.arg_type_size", i32 4, !"air.arg_type_align_size", i32 4, !"air.arg_type_name", !"uint", !"air.arg_name", !"o"}
!13 = !{i32 1, !"air.thread_position_in_grid", !"air.arg_type_name", !"uint", !"air.arg_name", !"i"}
!14 = !{i32 2, !"air.thread_index_in_threadgroup", !"air.arg_type_name", !"uint", !"air.arg_name", !"l"}
!15 = !{!"air.compile.denorms_disable"}
!16 = !{!"air.compile.fast_math_enable"}
!17 = !{!"air.compile.framebuffer_fetch_enable"}
!18 = !{!"Apple metal version 32023.922 (metalfe-32023.922.4)"}
!19 = !{i32 2, i32 9, i32 0}
!20 = !{!"Metal", i32 4, i32 1, i32 0}
!21 = !{!"tg_bool.metal"}
!22 = !{!23, !23, i64 0}
!23 = !{!"bool", !24, i64 0}
!24 = !{!"omnipotent char", !25, i64 0}
!25 = !{!"Simple C++ TBAA"}
!26 = !{!27, !27, i64 0}
!27 = !{!"int", !24, i64 0}
!28 = !{!29}
!29 = distinct !{!29, !30, !"air-alias-scope-arg(0)"}
!30 = distinct !{!30, !"air-alias-scopes(tg_flag)"}
!31 = !{i8 0, i8 2}
