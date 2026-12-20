# Two patches to mruby 4.1.1, run in the folder of its source by container-build.sh.
# (A patch that doesn't apply is an error: the version has changed.)

def patch(file, old, new)
  s = File.binread(file)
  raise "patch does not apply to #{file}: #{old[0, 40].inspect}" unless s.scan(old).size == 1
  File.binwrite(file, s.sub(old) { new })
end

# 1. `$!` is the exception that a rescue clause caught, as in Ruby (mruby has no `$!`). It is set
# when a rescue starts; unlike Ruby's it is not reset when the rescue ends.
patch("src/vm.c",
      "      regs[a] = exc;\n      NEXT;\n    }\n    CASE(OP_RESCUE, BB) {",
      "      regs[a] = exc;\n      mrb_gv_set(mrb, mrb_intern_lit(mrb, \"$!\"), exc);\n      NEXT;\n    }\n    CASE(OP_RESCUE, BB) {")

# 2. A call is on the line of its method name, as in Ruby, not on the line of its last argument
# (backtraces, __LINE__-like locations and the lines that the Vagrantfile loader reports).
f = "mrbgems/mruby-compiler/src/codegen.c"
patch(f,
      "  CAST(call);\n  const mrc_sym sym = cast->name;\n\n  if (val && (cast->base.flags & PM_CALL_NODE_FLAGS_ATTRIBUTE_WRITE) &&",
      "  CAST(call);\n  const mrc_sym sym = cast->name;\n" \
      "  int call_line = s->lineno;\n" \
      "  if (cast->message_loc.start) {\n" \
      "    call_line += pm_newline_list_line(&s->c->p->newline_list, cast->message_loc.start, 1) -\n" \
      "                 pm_newline_list_line(&s->c->p->newline_list, ((pm_node_t *)tree)->location.start, 1);\n" \
      "  }\n\n" \
      "  if (val && (cast->base.flags & PM_CALL_NODE_FLAGS_ATTRIBUTE_WRITE) &&")
patch(f,
      "  push();pop();\n  s->sp = sp_save;\n\n  if (!noop && sym == MRC_OPSYM_2(add) && n == 1)  {",
      "  push();pop();\n  s->sp = sp_save;\n  s->lineno = call_line;\n\n  if (!noop && sym == MRC_OPSYM_2(add) && n == 1)  {")

# 3. Messages as Ruby words them, for the mistakes that Vagrantfiles make: a frozen object is
# shown ("can't modify frozen String: \"web\""), an implicit conversion fails with "no implicit
# conversion of Integer into String", and Hash#fetch says "key not found: :k".
patch("src/error.c",
      "  mrb_raisef(mrb, E_FROZEN_ERROR, \"can't modify frozen %T\", v);",
      "  mrb_raisef(mrb, E_FROZEN_ERROR, \"can't modify frozen %T: %!v\", v, v);")
{ "Integer" => 655, "String" => 761, "Array" => 792, "Hash" => 823 }.each_key do |k|
  f = "src/object.c"
  s = File.binread(f)
  re = /"%Y cannot be converted to #{k}"/
  raise "patch does not apply to object.c: #{k}" unless s.scan(re).size == 1
  File.binwrite(f, s.sub(re) { "\"no implicit conversion of %Y into #{k}\"" })
end
patch("mrbgems/mruby-hash-ext/mrblib/hash.rb",
      "raise KeyError, \"Key not found: \#{key.inspect}\"",
      "raise KeyError, \"key not found: \#{key.inspect}\"")

# 4. "wrong number of arguments (given 0, expected 1..2)" and "expected 1+", and the keyword errors
# name the keyword as Ruby does: "missing keyword: :a", "unknown keyword: :b".
patch("src/vm.c",
      "static void\nargnum_error(mrb_state *mrb, mrb_int num)\n{",
      "static void\nargnum_error(mrb_state *mrb, mrb_int num, mrb_int max)\n{")
patch("src/vm.c",
      "  mrb_value str = mrb_format(mrb, \"wrong number of arguments (given %i, expected %i)\", argc, num);\n  mrb_value exc = mrb_exc_new_str(mrb, E_ARGUMENT_ERROR, str);\n  mrb_exc_set(mrb, exc);\n}\n\nstatic mrb_bool\nbreak_tag_p",
      "  mrb_value str;\n  if (max == num) str = mrb_format(mrb, \"wrong number of arguments (given %i, expected %i)\", argc, num);\n" \
      "  else if (max < 0) str = mrb_format(mrb, \"wrong number of arguments (given %i, expected %i+)\", argc, num);\n" \
      "  else str = mrb_format(mrb, \"wrong number of arguments (given %i, expected %i..%i)\", argc, num, max);\n" \
      "  mrb_value exc = mrb_exc_new_str(mrb, E_ARGUMENT_ERROR, str);\n  mrb_exc_set(mrb, exc);\n}\n\nstatic mrb_bool\nbreak_tag_p")
patch("src/vm.c", "      argnum_error(mrb, m1);\n", "      argnum_error(mrb, m1, m1);\n")
patch("src/vm.c", "      argnum_error(mrb, m1+m2);\n", "      argnum_error(mrb, m1+m2, r ? -1 : m1+o+m2);\n")
patch("src/vm.c", "RAISE_FORMAT(mrb, E_ARGUMENT_ERROR, \"missing keyword: %v\", k);", "RAISE_FORMAT(mrb, E_ARGUMENT_ERROR, \"missing keyword: %!v\", k);")
patch("src/vm.c", "RAISE_FORMAT(mrb, E_ARGUMENT_ERROR, \"unknown keyword: %v\", key1);", "RAISE_FORMAT(mrb, E_ARGUMENT_ERROR, \"unknown keyword: %!v\", key1);")
patch("src/class.c", "\"missing keyword: %n\", *kname);", "\"missing keyword: :%n\", *kname);")
patch("src/class.c", "\"unknown keyword: %v\", ksrc);", "\"unknown keyword: %!v\", ksrc);")

# 5. `1 + "a"` is "String can't be coerced into Integer" and `1 + nil` "nil can't be coerced into
# Integer", as in Ruby (mruby: "String cannot be converted to Float").
f = "src/numeric.c"
patch(f, "#include <string.h>\n",
      "#include <string.h>\n#include <mruby/error.h>\n\nstatic mrb_float\ncoerce_fail(mrb_state *mrb, mrb_value y, const char *into)\n{\n" \
      "  /* %Y leaves mrb_format in inspect mode for what follows it: build the rest by hand */\n" \
      "  mrb_value m = mrb_format(mrb, \"%Y\", y);\n" \
      "  mrb_str_cat_cstr(mrb, m, \" can't be coerced into \");\n  mrb_str_cat_cstr(mrb, m, into);\n" \
      "  mrb_exc_raise(mrb, mrb_exc_new_str(mrb, E_TYPE_ERROR, m));\n  return 0;\n}\n")
{ "return mrb_float_value(mrb, a + mrb_as_float(mrb, y));" => "Float",
  "return mrb_float_value(mrb, a - mrb_as_float(mrb, y));" => "Float",
  "return mrb_float_value(mrb, a * mrb_as_float(mrb, y));" => "Float",
  "return mrb_float_value(mrb, (mrb_float)a + mrb_as_float(mrb, y));" => "Integer",
  "return mrb_float_value(mrb, (mrb_float)a - mrb_as_float(mrb, y));" => "Integer",
  "return mrb_float_value(mrb, mrb_div_float((mrb_float)a, mrb_as_float(mrb, y)));" => "Integer" }.each do |old, into|
  patch(f, old, old.sub("mrb_as_float(mrb, y)", "coerce_fail(mrb, y, \"#{into}\")"))
end

# 6. Comparison errors name the other value as Ruby does: "comparison of Integer with nil failed".
patch("src/numeric.c", "\"comparison of %t with %t failed\", v1, v2);", "\"comparison of %T with %Y failed\", v1, v2);")
patch("src/array.c", "mrb_raise(mrb, E_ARGUMENT_ERROR, \"comparison failed\");", "mrb_raisef(mrb, E_ARGUMENT_ERROR, \"comparison of %T with %Y failed\", a_val, b_val);")

# 7. Pattern matching. The compiler's own (codegen_pattern_1 and the three nodes that use it) gave
# wrong answers without an error: see patmatch.inc.c, which replaces it, and the gem mruby-patmatch
# (the Ruby side). The old code is cut out whole, from its first comment to the next function.
f = "mrbgems/mruby-compiler/src/codegen.c"
s = File.binread(f)
a = s.index("/* Generate pattern matching code for a single pattern.\n")
b = s.index("static void\nfor_body(mrc_codegen_scope *s, mrc_node *tree)")
raise "pattern matching code not found" unless a && b && a < b
raise "pattern matching code is not what was expected" unless s[a...b].scan("codegen_pattern_1(").size == 4
s[a...b] = File.binread(File.join(__dir__, "patmatch.inc.c")) + "\n"
a = s.index("    case PM_MATCH_PREDICATE_NODE:\n")
b = s.index("    case PM_SELF_NODE:\n", a)
raise "match nodes not found" unless a && b
raise "match nodes are not what was expected" unless s[a...b].scan(/^    case PM_\w+:/).size == 3
s[a...b] = "    case PM_MATCH_PREDICATE_NODE:\n      codegen_match_predicate(s, tree, val);\n      break;\n" \
           "    case PM_MATCH_REQUIRED_NODE:\n      codegen_match_required(s, tree, val);\n      break;\n" \
           "    case PM_CASE_MATCH_NODE:\n      codegen_case_match(s, tree, val);\n      break;\n"
File.binwrite(f, s)

# 8. `super` without arguments passes the method's own arguments on, and its keyword arguments
# too: mruby gave the callee only what is left in the keyword dictionary after the named
# keywords were taken out of it (so `def hi(k: 2); super; end` lost k). The compiler writes the
# named keywords of the method into the dictionary again.
f = "mrbgems/mruby-compiler/src/codegen.c"
patch(f, "  uint16_t lineno;\n\n  mrc_code *iseq;\n",
      "  uint16_t lineno;\n\n  int nkw;             /* the named keywords of the method (for `super` without arguments) */\n  mrc_sym *kwsyms;\n\n  mrc_code *iseq;\n")
patch(f, "        mrc_sym kwd_sym = kwd->name;\n\n        if (nint((mrc_node *)kwd) == PM_OPTIONAL_KEYWORD_PARAMETER_NODE) {",
      "        mrc_sym kwd_sym = kwd->name;\n\n" \
      "        if (i == 0) {\n          s->kwsyms = (mrc_sym *)codegen_palloc(s, sizeof(mrc_sym) * ka);\n          s->nkw = (int)ka;\n        }\n" \
      "        s->kwsyms[i] = kwd_sym;\n\n        if (nint((mrc_node *)kwd) == PM_OPTIONAL_KEYWORD_PARAMETER_NODE) {")
patch(f, "        /* keyword arguments */\n        if (ainfo & 0x1) {\n          n |= CALL_MAXARGS<<4;\n          push();\n        }\n        /* block argument */\n        if (cast->block) {\n          push();",
      "        /* keyword arguments */\n        if (ainfo & 0x1) {\n          n |= CALL_MAXARGS<<4;\n          push();\n" \
      "          if (s2 && s2->nkw > 0) {\n" \
      "            /* the dictionary at sp+2 lost the named keywords: build one with them (and what is left) */\n" \
      "            int kd_reg = cursp();\n            int base = cursp();\n            int t;\n            int j;\n            push();   /* the dictionary is at sp+2 and the block at sp+3: work above them */\n            push();\n            t = cursp();\n" \
      "            genop_2(s, OP_HASH, t, 0);\n            push();\n" \
      "            gen_move(s, cursp(), kd_reg, 1);\n" \
      "            {\n              int skip = genjmp2(s, OP_JMPNIL, cursp(), 0, 1);\n              genop_1(s, OP_HASHCAT, t);\n              dispatch(s, skip);\n            }\n" \
      "            for (j = 0; j < s2->nkw; j++) {\n" \
      "              genop_2(s, OP_LOADSYM, cursp(), new_sym(s, s2->kwsyms[j]));\n              push();\n" \
      "              if (lv == 0) gen_move(s, cursp(), lv_idx(s, s2->kwsyms[j]), 1);\n              else gen_getupvar(s, cursp(), s2->kwsyms[j]);\n              push();\n" \
      "            }\n" \
      "            genop_2(s, OP_HASHADD, t, s2->nkw);\n            s->sp = t + 1;\n" \
      "            gen_move(s, kd_reg, t, 1);\n            s->sp = base;\n" \
      "          }\n" \
      "        }\n        /* block argument */\n        if (cast->block) {\n          push();")

# 9. Exceptions raised while another is being rescued get it as their `cause` (@__cause: the
# prelude's Exception#cause reads it), as in Ruby; and `$!` is what it was before a begin/rescue
# when that ends (mruby leaves the last exception in it for good).
patch("src/error.c", "    if (mrb->exc != mrb->nomem_err && !mrb_frozen_p(mrb->exc)) {\n      mrb_keep_backtrace(mrb, exc);\n    }\n  }\n}\n",
      "    if (mrb->exc != mrb->nomem_err && !mrb_frozen_p(mrb->exc)) {\n      mrb_keep_backtrace(mrb, exc);\n    }\n" \
      "    if (mrb->exc->tt == MRB_TT_EXCEPTION && mrb->exc != mrb->nomem_err && !mrb_frozen_p(mrb->exc)) {\n" \
      "      mrb_value prev = mrb_gv_get(mrb, mrb_intern_lit(mrb, \"$!\"));\n" \
      "      mrb_sym cs = mrb_intern_lit(mrb, \"@__cause\");\n" \
      "      if (mrb_type(prev) == MRB_TT_EXCEPTION && mrb_obj_ptr(prev) != mrb->exc && mrb_obj_ptr(prev)->tt == MRB_TT_EXCEPTION && !mrb_iv_defined(mrb, exc, cs)) {\n" \
      "        mrb_iv_set(mrb, exc, cs, prev);\n      }\n    }\n  }\n}\n")
s = File.binread("src/vm.c")
raise "unexpected yield" unless s.scan("\"unexpected yield\"").size == 2
File.binwrite("src/vm.c", s.gsub("\"unexpected yield\"", "\"no block given (yield)\""))
f = "mrbgems/mruby-compiler/src/codegen.c"
patch(f, "      int catch_entry, begin, end;\n\n      /* for ensure */\n",
      "      int catch_entry, begin, end;\n      int save_exc = -1, save_sp0 = cursp();\n\n" \
      "      /* `$!` goes back to what it was when the begin ends */\n" \
      "      if (cast->rescue_clause) {\n        save_exc = cursp();\n        genop_2(s, OP_GETGV, save_exc, new_sym(s, pm_sym(s, \"$!\")));\n        push();\n      }\n\n      /* for ensure */\n")
patch(f, "           whose value is used shared its register with whatever came next:\n           the argument after `(begin ensure end)` overwrote it, and a splat\n           after it left the VM reading an array that was not there. */\n        push();\n      }\n      break;\n",
      "           whose value is used shared its register with whatever came next:\n           the argument after `(begin ensure end)` overwrote it, and a splat\n           after it left the VM reading an array that was not there. */\n        push();\n      }\n" \
      "      if (save_exc >= 0) {\n" \
      "        genop_2(s, OP_SETGV, save_exc, new_sym(s, pm_sym(s, \"$!\")));\n" \
      "        if (val) {\n          gen_move(s, save_sp0, save_sp0 + 1, 1);\n          s->sp = save_sp0 + 1;\n        }\n        else {\n          s->sp = save_sp0;\n        }\n" \
      "      }\n      break;\n")

# 10. `a, b = obj` and `|a, b|` call obj.to_ary when obj has it (mruby takes obj as the one value).
patch("src/vm.c", "static int\nvm_op_argary(",
      "static mrb_value\nmasgn_to_ary(mrb_state *mrb, mrb_value v)\n{\n" \
      "  mrb_sym m = mrb_intern_lit(mrb, \"to_ary\");\n  mrb_value r;\n\n" \
      "  if (mrb_array_p(v) || mrb_immediate_p(v) || !mrb_respond_to(mrb, v, m)) return v;\n" \
      "  r = mrb_funcall_argv(mrb, v, m, 0, NULL);\n" \
      "  if (mrb_array_p(r)) return r;\n  if (mrb_nil_p(r)) return v;\n" \
      "  mrb_raisef(mrb, E_TYPE_ERROR, \"can't convert %C to Array (%C#to_ary gives %C)\", mrb_obj_class(mrb, v), mrb_obj_class(mrb, v), mrb_obj_class(mrb, r));\n" \
      "  return v;\n}\n\nstatic int\nvm_op_argary(")
patch("src/vm.c", "    CASE(OP_AREF, BBB) {\n      mrb_value v = regs[b];\n\n      if (!mrb_array_p(v)) {\n",
      "    CASE(OP_AREF, BBB) {\n      mrb_value v = regs[b];\n\n      if (!mrb_array_p(v) && !mrb_immediate_p(v)) {\n        v = masgn_to_ary(mrb, v);\n        ci = mrb->c->ci;\n        if (mrb_array_p(v)) regs[b] = v;\n      }\n      if (!mrb_array_p(v)) {\n")
patch("src/vm.c", "      mrb_value v = regs[a];\n      int pre  = b;\n      int post = c;\n\n      if (!mrb_array_p(v)) {\n        v = ary_new_from_regs(mrb, 1, a);\n      }\n",
      "      mrb_value v = regs[a];\n      int pre  = b;\n      int post = c;\n\n      if (!mrb_array_p(v) && !mrb_immediate_p(v)) {\n        v = masgn_to_ary(mrb, v);\n        ci = mrb->c->ci;\n      }\n      if (!mrb_array_p(v)) {\n        v = ary_new_from_regs(mrb, 1, a);\n      }\n")

# 11. defined?: nil, true and false answer "nil", "true", "false"; `a && b` is an "expression"; `::A` is
# looked up; and what the compiler can't answer (a call with a receiver, other nodes) is refused
# instead of answered with nil, which was a wrong answer: the built-in Ruby then gives way to
# another Ruby.
f = "mrbgems/mruby-compiler/src/codegen.c"
patch(f, "      case PM_NIL_NODE: case PM_TRUE_NODE: case PM_FALSE_NODE:\n      case PM_RANGE_NODE: case PM_LAMBDA_NODE: case PM_DEFINED_NODE:",
      "      case PM_AND_NODE: case PM_OR_NODE:\n      case PM_RANGE_NODE: case PM_LAMBDA_NODE: case PM_DEFINED_NODE:")
patch(f, "        type = \"expression\";\n        break;\n      case PM_SELF_NODE:\n        type = \"self\";",
      "        type = \"expression\";\n        break;\n      case PM_NIL_NODE:\n        type = \"nil\";\n        break;\n      case PM_TRUE_NODE:\n        type = \"true\";\n        break;\n      case PM_FALSE_NODE:\n        type = \"false\";\n        break;\n      case PM_SELF_NODE:\n        type = \"self\";")
patch(f, "            arg = ((pm_constant_read_node_t *)cp->parent)->name;\n            arg2 = cp->name;\n          }\n",
      "            arg = ((pm_constant_read_node_t *)cp->parent)->name;\n            arg2 = cp->name;\n          }\n          else if (!cp->parent) {\n            helper = MRC_SYM_2(defined_const_q);\n            arg = cp->name;\n          }\n          else {\n            codegen_error(s, \"Not implemented: defined? of a constant path\");\n          }\n")
patch(f, "          helper = MRC_SYM_2(defined_method_q);\n          arg = ((pm_call_node_t *)cast->value)->name;\n        }\n        break;\n      default:\n        break;\n      }\n",
      "          helper = MRC_SYM_2(defined_method_q);\n          arg = ((pm_call_node_t *)cast->value)->name;\n        }\n        else {\n          codegen_error(s, \"Not implemented: defined? of a call with a receiver\");\n        }\n        break;\n      default:\n        codegen_error(s, \"Not implemented: defined? of this expression\");\n        break;\n      }\n")

# 12. A `return` in a rescue clause puts `$!` back too (the end of the begin is not reached then).
patch(f, "  int nkw;             /* the named keywords", "  int nrsave;          /* the registers that hold `$!` of the rescue clauses that are being compiled */\n  int rsave[16];\n  int nkw;             /* the named keywords")
patch(f, "        /* rescue */\n        gen_rescue(s, (mrc_node *)cast->rescue_clause, &pos1, &exc, &exend, val);\n",
      "        /* rescue */\n        {\n          int pushed = (save_exc >= 0 && s->nrsave < 16);\n          if (pushed) s->rsave[s->nrsave++] = save_exc;\n" \
      "          gen_rescue(s, (mrc_node *)cast->rescue_clause, &pos1, &exc, &exend, val);\n          if (pushed) s->nrsave--;\n        }\n")
patch(f, "      else {\n        genop_1(s, OP_LOADNIL, cursp());\n      }\n      if (s->loop) {\n        gen_return(s, OP_RETURN_BLK, cursp());",
      "      else {\n        genop_1(s, OP_LOADNIL, cursp());\n      }\n" \
      "      if (s->nrsave > 0) {\n        genop_2(s, OP_SETGV, s->rsave[0], new_sym(s, pm_sym(s, \"$!\")));\n      }\n" \
      "      if (s->loop) {\n        gen_return(s, OP_RETURN_BLK, cursp());")

# 13. A block with several parameters called with one value that has to_ary takes it apart.
patch("src/vm.c", "  mrb_int argc = ci->n;\n  mrb_value *argv = regs+1;\n\n  mrb_int m1 = MRB_ASPEC_REQ(a);\n",
      "  mrb_int argc = ci->n;\n  mrb_value *argv;\n\n" \
      "  if (argc == 1 && ci->proc && !MRB_PROC_STRICT_P(ci->proc) && !mrb_array_p(regs[1]) && !mrb_immediate_p(regs[1]) &&\n" \
      "      MRB_ASPEC_REQ(a) + MRB_ASPEC_OPT(a) + MRB_ASPEC_REST(a) + MRB_ASPEC_POST(a) > 1) {\n" \
      "    mrb_value t = masgn_to_ary(mrb, regs[1]);\n    ci = mrb->c->ci;\n    if (mrb_array_p(t)) regs[1] = t;\n  }\n" \
      "  argv = regs+1;\n\n  mrb_int m1 = MRB_ASPEC_REQ(a);\n")

# 14. Hash#inspect writes a symbol key that is not a plain label quoted, as Ruby 3.4 does: {"a b": 1}, {"a=": 1}.
patch("src/hash.c", "static mrb_value\nmrb_hash_to_s(mrb_state *mrb, mrb_value self)\n{",
      "static mrb_bool\nhash_label_p(mrb_state *mrb, mrb_value name)\n{\n" \
      "  const unsigned char *p = (const unsigned char*)RSTRING_PTR(name);\n  mrb_int n = RSTRING_LEN(name), i;\n\n" \
      "  if (n == 0) return FALSE;\n" \
      "  for (i = 0; i < n; i++) {\n    unsigned char c = p[i];\n" \
      "    if (c >= 0x80 || c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) continue;\n" \
      "    if (i > 0 && c >= '0' && c <= '9') continue;\n" \
      "    if (i == n-1 && i > 0 && (c == '?' || c == '!')) continue;\n    return FALSE;\n  }\n  return TRUE;\n}\n\n" \
      "static mrb_value\nmrb_hash_to_s(mrb_state *mrb, mrb_value self)\n{")
patch("src/hash.c", "    if (mrb_symbol_p(stored)) {\n      mrb_str_cat_str(mrb, ret, mrb_obj_as_string(mrb, stored));\n",
      "    if (mrb_symbol_p(stored)) {\n      mrb_value nm = mrb_sym_str(mrb, mrb_symbol(stored));\n" \
      "      mrb_str_cat_str(mrb, ret, hash_label_p(mrb, nm) ? nm : mrb_str_inspect(mrb, nm));\n")

# 15. `f(**nil)` and `{**nil}` add nothing (Ruby 3.4).
patch("src/vm.c", "      mrb_ensure_hash_type(mrb, hash);\n      mrb_hash_merge(mrb, hash, regs[a+1]);\n",
      "      mrb_ensure_hash_type(mrb, hash);\n      if (!mrb_nil_p(regs[a+1])) mrb_hash_merge(mrb, hash, regs[a+1]);\n")

# 16. An empty keyword splat (`f(**{})`, `f(**nil)`) passes nothing to a method without keyword
# parameters (mruby counted it as an argument: "wrong number of arguments (given 0, expected 0)").
patch("src/vm.c", "  mrb_int argc = ci->n;\n  mrb_value *argv;\n\n",
      "  mrb_int argc = ci->n;\n  mrb_value *argv;\n\n" \
      "  if (ci->kw && !(MRB_ASPEC_KEY(a) > 0 || MRB_ASPEC_KDICT(a))) {\n" \
      "    mrb_value kd0 = regs[mrb_ci_kidx(ci)];\n" \
      "    if (mrb_nil_p(kd0) || (mrb_hash_p(kd0) && mrb_hash_size(mrb, kd0) == 0)) {\n" \
      "      mrb_int bi = ci_bidx(ci);\n      regs[bi-1] = regs[bi];\n      SET_NIL_VALUE(regs[bi]);\n      ci->kw = 0;\n    }\n  }\n\n")

# 17. `nil&.x ||= v` (and &&=, +=) used as a value is nil (the register of the result was left as it was).
patch("mrbgems/mruby-compiler/src/codegen.c",
      "        int recv = cursp()-1;\n        gen_move(s, cursp(), recv, 1);\n        skip = genjmp2_0(s, OP_JMPNIL, cursp(), val);",
      "        int recv = cursp()-1;\n        if (0 <= vsp) gen_move(s, vsp, recv, 1);\n        gen_move(s, cursp(), recv, 1);\n        skip = genjmp2_0(s, OP_JMPNIL, cursp(), val);")
