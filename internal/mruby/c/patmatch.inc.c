/* Pattern matching (case/in, `expr => pattern`, `expr in pattern`) for the mruby compiler.
 *
 * patch-mruby.rb puts this text into mrbgems/mruby-compiler/src/codegen.c in place of the
 * pattern matching code that mruby 4.1.1 has there: that code gave wrong answers (a hash pattern
 * with a String value never matched, the subject was overwritten by the value of the last key
 * tried, #deconstruct was sent to objects that don't have it, bindings were lost inside blocks,
 * `^(expr)` and `^@ivar` never matched) and nothing in it was checked against Ruby.
 *
 * Written from the description of pattern matching in Ruby's documentation. The tests are
 * internal/vagrantfile/testdata/core/pattern_*.rb, which run the same programs with Ruby 3.4.
 *
 * What is generated is simple: control flow and bindings are bytecode of the usual kind, and the
 * Ruby-level behaviour (respond_to?, deconstruct, deconstruct_keys, ===, the error messages) is
 * in the Kernel methods __pm_*, which the gem mruby-patmatch (mrblib/patmatch.rb) defines.
 *
 * Registers: a pattern is matched against the value in register `tgt`, which is below the stack
 * pointer and is never written. Temporaries are above it and are released before the function
 * returns. On failure the code jumps to the chain `*fail` (the caller resets the stack pointer to
 * what it was at the label).
 */

typedef struct {
  int head;    /* the register of the subject of the case, or -1 */
  int cache;   /* the register of the case's array that remembers #deconstruct, or -1 */
} pm_ctx;

static void pm_match(mrc_codegen_scope *s, mrc_node *pat, int tgt, uint32_t *fail, pm_ctx *cx);

static mrc_sym
pm_sym(mrc_codegen_scope *s, const char *name)
{
  return nsym(s->c->p, (const uint8_t*)name, strlen(name));
}

/* Call self.NAME(args): the receiver's slot and ARGC arguments are the top of the stack. The
   result is in the receiver's slot, which stays on the stack (the arguments are popped). */
static void
pm_ssend(mrc_codegen_scope *s, const char *name, int argc)
{
  int recv = cursp() - argc - 1;
  push(); pop();                 /* the block slot must be in the frame */
  genop_3(s, OP_SSEND, recv, new_sym(s, pm_sym(s, name)), argc);
  pop_n(argc);
}

static void
pm_arg_reg(mrc_codegen_scope *s, int reg)
{
  gen_move(s, cursp(), reg, 1);
  push();
}

static void
pm_arg_int(mrc_codegen_scope *s, int n)
{
  gen_int(s, cursp(), n);
  push();
}

static void
pm_arg_bool(mrc_codegen_scope *s, int b)
{
  genop_1(s, b ? OP_LOADTRUE : OP_LOADFALSE, cursp());
  push();
}

static void
pm_arg_nil(mrc_codegen_scope *s)
{
  genop_1(s, OP_LOADNIL, cursp());
  push();
}

/* Jump to *fail when the register is false or nil. */
static void
pm_fail_unless(mrc_codegen_scope *s, int reg, uint32_t *fail)
{
  *fail = genjmp2(s, OP_JMPNOT, reg, *fail, 1);
}

/* EXPR === the value */
static void
pm_eqq(mrc_codegen_scope *s, mrc_node *expr, int tgt, uint32_t *fail)
{
  int r = cursp();
  push();
  codegen(s, expr, VAL);
  pm_arg_reg(s, tgt);
  pm_ssend(s, "__pm_eqq", 2);
  pm_fail_unless(s, r, fail);
  pop();
}

/* The register holds a value to bind to a target (a local variable, with its depth). */
static void
pm_bind(mrc_codegen_scope *s, mrc_node *target, int reg)
{
  gen_assignment(s, target, NULL, reg, VAL);   /* VAL: no peephole, the register is read again */
}

static void
pm_check_count(mrc_codegen_scope *s, size_t n)
{
  if (n > 200) codegen_error(s, "too complex pattern");
}

static void
pm_array(mrc_codegen_scope *s, pm_array_pattern_node_t *ap, int tgt, uint32_t *fail, pm_ctx *cx)
{
  int np = (int)ap->requireds.size, nq = (int)ap->posts.size;
  int i, r;

  pm_check_count(s, ap->requireds.size + ap->posts.size);
  if (ap->constant) pm_eqq(s, (mrc_node *)ap->constant, tgt, fail);

  r = cursp();
  push();
  pm_arg_reg(s, tgt);
  pm_arg_int(s, np + nq);
  pm_arg_bool(s, ap->rest != NULL);
  if (cx && cx->cache >= 0 && tgt == cx->head) pm_arg_reg(s, cx->cache);
  else pm_arg_nil(s);
  pm_ssend(s, "__pm_arr", 4);
  *fail = genjmp2(s, OP_JMPNIL, r, *fail, 1);

  for (i = 0; i < np; i++) {
    int e = cursp();
    genop_3(s, OP_AREF, e, r, i);
    push();
    pm_match(s, ap->requireds.nodes[i], e, fail, cx);
    pop();
  }
  if (ap->rest && nint(ap->rest) == PM_SPLAT_NODE) {
    pm_splat_node_t *sp = (pm_splat_node_t *)ap->rest;
    if (sp->expression) {
      int q = cursp();
      push();
      pm_arg_reg(s, r);
      pm_arg_int(s, np);
      pm_arg_int(s, nq);
      pm_ssend(s, "__pm_slice", 3);
      pm_bind(s, (mrc_node *)sp->expression, q);
      pop();
    }
  }
  for (i = 0; i < nq; i++) {
    int e = cursp();
    gen_move(s, e, r, 1);
    push();
    gen_int(s, cursp(), -(nq - i));
    push();
    genop_1(s, OP_GETIDX, e);
    binop_reserve(s, e);
    pop();
    pm_match(s, ap->posts.nodes[i], e, fail, cx);
    pop();
  }
  pop();                         /* r */
}

/* [*pre, a, b, *post]: the first place where all of a, b match. */
static void
pm_find(mrc_codegen_scope *s, pm_find_pattern_node_t *fp, int tgt, uint32_t *fail, pm_ctx *cx)
{
  int n = (int)fp->requireds.size;
  int a, idx, lim, j;
  uint32_t notfound = JMPLINK_START, done = JMPLINK_START, nextfail = JMPLINK_START;
  uint32_t loop;

  pm_check_count(s, fp->requireds.size);
  if (fp->constant) pm_eqq(s, (mrc_node *)fp->constant, tgt, fail);

  a = cursp();
  push();
  pm_arg_reg(s, tgt);
  pm_arg_int(s, n);
  pm_arg_bool(s, 1);
  if (cx && cx->cache >= 0 && tgt == cx->head) pm_arg_reg(s, cx->cache);
  else pm_arg_nil(s);
  pm_ssend(s, "__pm_arr", 4);
  *fail = genjmp2(s, OP_JMPNIL, a, *fail, 1);

  idx = cursp();
  gen_int(s, idx, 0);
  push();
  lim = cursp();                 /* the last index at which the elements can start */
  gen_move(s, lim, a, 1);
  push();
  push(); pop();
  genop_3(s, OP_SEND, lim, new_sym(s, pm_sym(s, "size")), 0);
  genop_2(s, OP_SUBI, lim, n);
  binop_reserve(s, lim);

  loop = new_label(s);
  {
    int c = cursp();
    gen_move(s, c, idx, 1);
    push();
    gen_move(s, c + 1, lim, 1);
    push();
    genop_1(s, OP_LE, c);
    binop_reserve(s, c);
    pop_n(2);
    notfound = genjmp2(s, OP_JMPNOT, c, notfound, 1);
  }
  for (j = 0; j < n; j++) {
    int e = cursp();
    gen_move(s, e, a, 1);
    push();
    gen_move(s, e + 1, idx, 1);
    if (j > 0) {
      genop_2(s, OP_ADDI, e + 1, j);
      binop_reserve(s, e + 1);
    }
    push();
    genop_1(s, OP_GETIDX, e);
    binop_reserve(s, e);
    pop();
    pm_match(s, fp->requireds.nodes[j], e, &nextfail, cx);
    pop();
  }
  if (fp->left && ((pm_splat_node_t *)fp->left)->expression) {
    int q = cursp();
    push();
    pm_arg_reg(s, a);
    pm_arg_reg(s, idx);
    pm_ssend(s, "__pm_pre", 2);
    pm_bind(s, (mrc_node *)((pm_splat_node_t *)fp->left)->expression, q);
    pop();
  }
  if (fp->right && ((pm_splat_node_t *)fp->right)->expression) {
    int q = cursp();
    push();
    pm_arg_reg(s, a);
    gen_move(s, cursp(), idx, 1);
    genop_2(s, OP_ADDI, cursp(), n);
    binop_reserve(s, cursp());
    push();
    pm_ssend(s, "__pm_post", 2);
    pm_bind(s, (mrc_node *)((pm_splat_node_t *)fp->right)->expression, q);
    pop();
  }
  done = genjmp(s, OP_JMP, done);

  dispatch_linked(s, nextfail);
  genop_2(s, OP_ADDI, idx, 1);
  binop_reserve(s, idx);
  genjmp(s, OP_JMP, loop);

  dispatch_linked(s, notfound);
  {
    push();
    pm_arg_reg(s, a);
    pm_ssend(s, "__pm_findfail", 1);
    pop();
  }
  *fail = genjmp(s, OP_JMP, *fail);

  dispatch_linked(s, done);
  pop_n(3);                      /* lim, idx, a */
}

static void
pm_hash(mrc_codegen_scope *s, pm_hash_pattern_node_t *hp, int tgt, uint32_t *fail, pm_ctx *cx)
{
  int cnt = (int)hp->elements.size;
  int kr, h, i, all_keys;
  int splat_var = 0;

  pm_check_count(s, hp->elements.size);
  if (hp->constant) pm_eqq(s, (mrc_node *)hp->constant, tgt, fail);

  /* the array of the keys, for #deconstruct_keys */
  kr = cursp();
  for (i = 0; i < cnt; i++) {
    pm_assoc_node_t *as = (pm_assoc_node_t *)hp->elements.nodes[i];
    codegen(s, (mrc_node *)as->key, VAL);
  }
  genop_2(s, OP_ARRAY, kr, cnt);
  pop_n(cnt);
  push();

  if (hp->rest && nint(hp->rest) == PM_ASSOC_SPLAT_NODE && ((pm_assoc_splat_node_t *)hp->rest)->value) {
    splat_var = 1;
  }
  /* #deconstruct_keys gets nil, "all of them", when a rest is wanted or the hash must be empty */
  all_keys = hp->rest != NULL || cnt == 0;

  h = cursp();
  push();
  pm_arg_reg(s, tgt);
  if (all_keys) pm_arg_nil(s);
  else pm_arg_reg(s, kr);
  pm_ssend(s, "__pm_hash", 2);
  *fail = genjmp2(s, OP_JMPNIL, h, *fail, 1);

  if (hp->rest == NULL) {
    /* Ruby checks that all the keys are there, and then matches the values in order */
    for (i = 0; i < cnt; i++) {
      pm_assoc_node_t *as = (pm_assoc_node_t *)hp->elements.nodes[i];
      int r = cursp();
      push();
      pm_arg_reg(s, h);
      codegen(s, (mrc_node *)as->key, VAL);
      pm_ssend(s, "__pm_key", 2);
      pm_fail_unless(s, r, fail);
      pop();
    }
    for (i = 0; i < cnt; i++) {
      pm_assoc_node_t *as = (pm_assoc_node_t *)hp->elements.nodes[i];
      int e = cursp();
      gen_move(s, e, h, 1);
      push();
      codegen(s, (mrc_node *)as->key, VAL);
      genop_1(s, OP_GETIDX, e);
      binop_reserve(s, e);
      pop();
      pm_match(s, (mrc_node *)as->value, e, fail, cx);
      pop();
    }
    if (cnt == 0) {              /* `in {}` matches only an empty hash */
      int r = cursp();
      push();
      pm_arg_reg(s, h);
      pm_ssend(s, "__pm_empty", 1);
      pm_fail_unless(s, r, fail);
      pop();
    }
  }
  else {
    /* with a rest, Ruby works on a copy and takes the keys out of it one by one */
    int w = cursp();
    push();
    pm_arg_reg(s, h);
    pm_ssend(s, "__pm_dup", 1);
    for (i = 0; i < cnt; i++) {
      pm_assoc_node_t *as = (pm_assoc_node_t *)hp->elements.nodes[i];
      int r = cursp();
      push();
      pm_arg_reg(s, w);
      codegen(s, (mrc_node *)as->key, VAL);
      pm_ssend(s, "__pm_key", 2);
      pm_fail_unless(s, r, fail);
      pop();
    }
    for (i = 0; i < cnt; i++) {
      pm_assoc_node_t *as = (pm_assoc_node_t *)hp->elements.nodes[i];
      int e = cursp();
      gen_move(s, e, w, 1);
      push();
      codegen(s, (mrc_node *)as->key, VAL);
      push(); pop();
      genop_3(s, OP_SEND, e, new_sym(s, pm_sym(s, "delete")), 1);
      pop();
      pm_match(s, (mrc_node *)as->value, e, fail, cx);
      pop();
    }
    if (nint(hp->rest) == PM_NO_KEYWORDS_PARAMETER_NODE) {
      int r = cursp();
      push();
      pm_arg_reg(s, w);
      pm_ssend(s, "__pm_nilrest", 1);
      pm_fail_unless(s, r, fail);
      pop();
    }
    else if (splat_var) {
      pm_bind(s, (mrc_node *)((pm_assoc_splat_node_t *)hp->rest)->value, w);
    }
    pop();                       /* w */
  }
  pop_n(2);                      /* h, kr */
}

static void
pm_match(mrc_codegen_scope *s, mrc_node *pat, int tgt, uint32_t *fail, pm_ctx *cx)
{
  int rlev = s->rlev;

  s->rlev++;
  if (s->rlev > MRC_CODEGEN_LEVEL_MAX) {
    codegen_error(s, "too complex pattern");
  }
  switch (nint(pat)) {
  case PM_IF_NODE:
  case PM_UNLESS_NODE:
    {                            /* a guard: Prism wraps the pattern in the if or unless */
      mrc_node *inner = NULL, *cond;
      int is_unless = nint(pat) == PM_UNLESS_NODE;
      pm_statements_node_t *st;
      int r;

      if (is_unless) {
        pm_unless_node_t *u = (pm_unless_node_t *)pat;
        st = u->statements;
        cond = (mrc_node *)u->predicate;
      }
      else {
        pm_if_node_t *f = (pm_if_node_t *)pat;
        st = f->statements;
        cond = (mrc_node *)f->predicate;
      }
      if (st && st->body.size > 0) inner = st->body.nodes[0];
      if (inner == NULL) codegen_error(s, "pattern guard without a pattern");
      pm_match(s, inner, tgt, fail, cx);
      r = cursp();
      push();
      codegen(s, cond, VAL);
      pm_arg_bool(s, is_unless);
      pm_ssend(s, "__pm_guard", 2);
      pm_fail_unless(s, r, fail);
      pop();
    }
    break;

  case PM_LOCAL_VARIABLE_TARGET_NODE:
    pm_bind(s, pat, tgt);
    break;

  case PM_IMPLICIT_NODE:         /* `{name:}`: the value is the variable named like the key */
    pm_match(s, (mrc_node *)((pm_implicit_node_t *)pat)->value, tgt, fail, cx);
    break;

  case PM_ALTERNATION_PATTERN_NODE:
    {
      pm_alternation_pattern_node_t *alt = (pm_alternation_pattern_node_t *)pat;
      uint32_t left_fail = JMPLINK_START, success = JMPLINK_START;
      int sp0 = cursp();

      pm_match(s, (mrc_node *)alt->left, tgt, &left_fail, cx);
      success = genjmp(s, OP_JMP, success);
      s->sp = sp0;
      dispatch_linked(s, left_fail);
      pm_match(s, (mrc_node *)alt->right, tgt, fail, cx);
      dispatch_linked(s, success);
    }
    break;

  case PM_CAPTURE_PATTERN_NODE:
    {
      pm_capture_pattern_node_t *cp = (pm_capture_pattern_node_t *)pat;
      pm_match(s, (mrc_node *)cp->value, tgt, fail, cx);
      pm_bind(s, (mrc_node *)cp->target, tgt);
    }
    break;

  case PM_PINNED_VARIABLE_NODE:
    pm_eqq(s, (mrc_node *)((pm_pinned_variable_node_t *)pat)->variable, tgt, fail);
    break;

  case PM_PINNED_EXPRESSION_NODE:
    pm_eqq(s, (mrc_node *)((pm_pinned_expression_node_t *)pat)->expression, tgt, fail);
    break;

  case PM_ARRAY_PATTERN_NODE:
    pm_array(s, (pm_array_pattern_node_t *)pat, tgt, fail, cx);
    break;

  case PM_FIND_PATTERN_NODE:
    pm_find(s, (pm_find_pattern_node_t *)pat, tgt, fail, cx);
    break;

  case PM_HASH_PATTERN_NODE:
    pm_hash(s, (pm_hash_pattern_node_t *)pat, tgt, fail, cx);
    break;

  default:                       /* a value: literal, constant, range, lambda... compared with === */
    pm_eqq(s, pat, tgt, fail);
    break;
  }
  s->rlev = rlev;
}

/* The compiler's own entry point, kept with its old signature. */
static void
codegen_pattern(mrc_codegen_scope *s, mrc_node *pattern, int target, uint32_t *fail_pos, int known_array_len)
{
  (void)known_array_len;
  pm_match(s, pattern, target, fail_pos, NULL);
}

/* raise NoMatchingPatternError (or ...KeyError) for the value in HEAD */
static void
pm_nomatch(mrc_codegen_scope *s, int head, int single)
{
  push();
  pm_arg_reg(s, head);
  pm_arg_bool(s, single);
  pm_ssend(s, "__pm_nomatch", 2);
  pop();
}

static void
codegen_match_predicate(mrc_codegen_scope *s, mrc_node *tree, int val)
{
  CAST(match_predicate);
  int head = cursp();
  uint32_t fail = JMPLINK_START, done;
  pm_ctx cx;

  codegen(s, (mrc_node *)cast->value, VAL);
  cx.head = head;
  cx.cache = cursp();
  genop_2(s, OP_ARRAY, cx.cache, 0);
  push();
  pm_match(s, (mrc_node *)cast->pattern, head, &fail, &cx);
  s->sp = head + 1;
  genop_1(s, OP_LOADTRUE, head);
  done = genjmp(s, OP_JMP, JMPLINK_START);
  dispatch_linked(s, fail);
  genop_1(s, OP_LOADFALSE, head);
  dispatch(s, done);
  if (!val) pop();
}

static void
codegen_match_required(mrc_codegen_scope *s, mrc_node *tree, int val)
{
  CAST(match_required);
  int head = cursp();
  uint32_t fail = JMPLINK_START, ok;
  pm_ctx cx;

  codegen(s, (mrc_node *)cast->value, VAL);
  cx.head = head;
  cx.cache = cursp();
  genop_2(s, OP_ARRAY, cx.cache, 0);
  push();
  pm_match(s, (mrc_node *)cast->pattern, head, &fail, &cx);
  s->sp = head + 1;
  ok = genjmp(s, OP_JMP, JMPLINK_START);
  dispatch_linked(s, fail);
  pm_nomatch(s, head, 1);
  dispatch(s, ok);
  if (val) genop_1(s, OP_LOADNIL, head);
  else pop();
}

static void
codegen_case_match(mrc_codegen_scope *s, mrc_node *tree, int val)
{
  CAST(case_match);
  int head = cursp();
  uint32_t end_jumps = JMPLINK_START;
  pm_ctx cx;
  size_t i;
  int single = cast->conditions.size == 1 && cast->else_clause == NULL;

  codegen(s, (mrc_node *)cast->predicate, VAL);
  cx.head = head;
  cx.cache = cursp();
  genop_2(s, OP_ARRAY, cx.cache, 0);
  push();

  for (i = 0; i < cast->conditions.size; i++) {
    pm_in_node_t *in_n = (pm_in_node_t *)cast->conditions.nodes[i];
    uint32_t fail = JMPLINK_START;

    pm_match(s, (mrc_node *)in_n->pattern, head, &fail, &cx);
    codegen(s, (mrc_node *)in_n->statements, VAL);
    gen_move(s, head, cursp() - 1, 1);
    pop();
    end_jumps = genjmp(s, OP_JMP, end_jumps);
    s->sp = cx.cache + 1;
    dispatch_linked(s, fail);
  }
  if (cast->else_clause) {
    codegen(s, (mrc_node *)cast->else_clause, VAL);
    gen_move(s, head, cursp() - 1, 1);
    pop();
  }
  else {
    pm_nomatch(s, head, single);
  }
  dispatch_linked(s, end_jumps);
  s->sp = cx.cache;              /* the cache is gone; the result is in head */
  if (!val) pop();
}
