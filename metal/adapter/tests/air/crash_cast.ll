; A call through a function cast to another parameter list, as CoreRE's fsBlurTransparent calls a constructor: the
; call passes (float, i32, <3 x float>) to a function of (float, <3 x float>). 27's Metal turns a call whose
; arguments it can cast into a direct call; this one stays, and IGIL ended the process on it (IGILInstructionCleanup).
; Refused: which argument goes to which parameter is not defined.
target datalayout = "e-p:64:64:64-i1:8:8-i8:8:8-i16:16:16-i32:32:32-i64:64:64-f32:32:32-f64:64:64-v16:16:16-v24:32:32-v32:32:32-v48:64:64-v64:64:64-v96:128:128-v128:128:128-v192:256:256-v256:256:256-v512:512:512-v1024:1024:1024-n8:16:32"
target triple = "air64_v29-apple-macosx27.2.0"

define internal float @helper(float %a, <3 x float> %b) {
  %x = extractelement <3 x float> %b, i64 0
  %s = fadd float %a, %x
  ret float %s
}

define void @cast_call(float addrspace(1)* noundef "air-buffer-no-alias" %o, i32 noundef %i) {
  %r = call float bitcast (float (float, <3 x float>)* @helper to float (float, i32, <3 x float>)*)(float 1.0, i32 %i, <3 x float> zeroinitializer)
  %p = getelementptr inbounds float, float addrspace(1)* %o, i32 %i
  store float %r, float addrspace(1)* %p, align 4
  ret void
}

!air.kernel = !{!0}
!air.version = !{!6}
!air.language_version = !{!7}
!0 = !{void (float addrspace(1)*, i32)* @cast_call, !1, !2}
!1 = !{}
!2 = !{!3, !4}
!3 = !{i32 0, !"air.buffer", !"air.location_index", i32 0, i32 1, !"air.read_write", !"air.address_space", i32 1, !"air.arg_type_size", i32 4, !"air.arg_type_align_size", i32 4, !"air.arg_type_name", !"float", !"air.arg_name", !"o"}
!4 = !{i32 1, !"air.thread_position_in_grid", !"air.arg_type_name", !"uint", !"air.arg_name", !"i"}
!6 = !{i32 2, i32 9, i32 0}
!7 = !{!"Metal", i32 4, i32 1, i32 0}
