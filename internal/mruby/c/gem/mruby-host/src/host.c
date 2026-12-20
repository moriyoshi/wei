/*
** The one thing that mruby gets from the Go program that embeds it: a host
** call. A call has a name and bytes in, and gives bytes back. Everything else
** that a Vagrantfile needs from outside (files, commands, ...) goes through
** it, written in Ruby on this side, in Go on the other.
**
** Also: running source with a file name (for __FILE__ and backtraces), and a
** list of the Ruby frames of the call stack (for __dir__).
*/
#include <mruby.h>
#include <mruby/array.h>
#include <mruby/string.h>
#include <mruby/compile.h>
#include <mruby/proc.h>
#include <mruby/debug.h>
#include <mruby/error.h>
#include <mruby/class.h>
#include <mruby/variable.h>
#include <string.h>
#include <stdlib.h>
#include <stdint.h>

/* The single import of the module. It returns the length of the answer, which is
 * copied to out when it fits; if it doesn't, call again with an empty name to
 * read the same answer again. A negative result is a failure of the call itself. */
__attribute__((import_module("host"), import_name("call")))
extern int32_t host_call_import(const char *op, int32_t oplen, const char *in, int32_t inlen,
                          char *out, int32_t outcap);

int32_t
host_call_c(const char *op, size_t oplen, const char *in, size_t inlen, char *out, size_t outcap)
{
  return host_call_import(op, (int32_t)oplen, in, (int32_t)inlen, out, (int32_t)outcap);
}

static mrb_value
host_call(mrb_state *mrb, mrb_value self)
{
  const char *op, *in;
  mrb_int oplen, inlen;
  char small[2048];
  mrb_get_args(mrb, "ss", &op, &oplen, &in, &inlen);
  int32_t n = host_call_import(op, (int32_t)oplen, in, (int32_t)inlen, small, (int32_t)sizeof(small));
  if (n < 0) {
    /* A failed call: -1-len, and the text of the error is the answer. */
    mrb_int len = -1 - (mrb_int)n;
    mrb_value msg = mrb_str_new(mrb, NULL, len);
    host_call_import("", 0, "", 0, RSTRING_PTR(msg), (int32_t)len);
    mrb_exc_raise(mrb, mrb_exc_new_str(mrb, E_RUNTIME_ERROR, msg));
  }
  if ((size_t)n <= sizeof(small)) return mrb_str_new(mrb, small, n);
  mrb_value s = mrb_str_new(mrb, NULL, n);
  int32_t m = host_call_import("", 0, "", 0, RSTRING_PTR(s), n);
  if (m != n) mrb_raise(mrb, E_RUNTIME_ERROR, "host call: the answer changed size");
  return s;
}

struct gen_args {
  struct mrb_parser_state *p;
  struct RProc *proc;
};

static mrb_value
gen_body(mrb_state *mrb, void *ud)
{
  struct gen_args *a = (struct gen_args *)ud;
  a->proc = mrb_generate_code(mrb, a->p);
  return mrb_nil_value();
}

/* Host.run(source, file, line) -> the value of the last expression. Runs at the
 * top level, with self = main, as load does. Syntax errors are a SyntaxError
 * whose message starts with "file:line:". */
static mrb_value
host_run(mrb_state *mrb, mrb_value self)
{
  const char *src, *file;
  mrb_int len, line;
  mrb_get_args(mrb, "szi", &src, &len, &file, &line);

  mrb_ccontext *c = mrb_ccontext_new(mrb);
  mrb_ccontext_filename(mrb, c, file);
  c->lineno = (uint16_t)line;
  c->capture_errors = TRUE;
  struct mrb_parser_state *p = mrb_parse_nstring(mrb, src, (size_t)len, c);
  if (p == NULL) {
    mrb_ccontext_free(mrb, c);
    mrb_raise(mrb, E_SYNTAX_ERROR, "could not start the parser");
  }
  if (p->nerr > 0) {
    char msg[512];
    unsigned long ln = (unsigned long)p->error_buffer[0].lineno;
    const char *m = p->error_buffer[0].message;
    snprintf(msg, sizeof(msg), "%s:%lu: %s", file, ln, m ? m : "syntax error");
    mrb_value e = mrb_str_new_cstr(mrb, msg);
    mrb_parser_free(p);
    mrb_ccontext_free(mrb, c);
    mrb_exc_raise(mrb, mrb_exc_new_str(mrb, E_SYNTAX_ERROR, e));
  }
  struct gen_args ga = { p, NULL };
  mrb_bool gen_failed = FALSE;
  mrb_value gen_exc = mrb_protect_error(mrb, gen_body, &ga, &gen_failed) ;
  mrb_parser_free(p);
  mrb_ccontext_free(mrb, c);
  if (gen_failed) {
    /* The code generator does not know a construct of the source: it is a
     * syntax this mruby does not have. */
    char msg[512];
    mrb_value m = mrb_obj_as_string(mrb, gen_exc);
    snprintf(msg, sizeof(msg), "%s:%d: %.*s", file, (int)line, (int)RSTRING_LEN(m) > 300 ? 300 : (int)RSTRING_LEN(m), RSTRING_PTR(m));
    mrb_exc_raise(mrb, mrb_exc_new_str(mrb, E_SYNTAX_ERROR, mrb_str_new_cstr(mrb, msg)));
  }
  struct RProc *proc = ga.proc;
  if (proc == NULL) mrb_raise(mrb, E_SYNTAX_ERROR, "could not generate code");
  /* Constants and classes go to Object, as in a file that is loaded. */
  MRB_PROC_SET_TARGET_CLASS(proc, mrb->object_class);
  return mrb_top_run(mrb, proc, mrb_top_self(mrb), 0);
}

/* Host.locs -> [[file, line, method_name_or_nil], ...] of the Ruby frames,
 * innermost first, starting with the caller of the method that called Host.locs. */
static mrb_value
host_locs(mrb_state *mrb, mrb_value self)
{
  mrb_value ary = mrb_ary_new(mrb);
  ptrdiff_t ciidx = mrb->c->ci - mrb->c->cibase;
  for (ptrdiff_t i = ciidx; i >= 0; i--) {
    mrb_callinfo *ci = &mrb->c->cibase[i];
    if (!ci->proc || MRB_PROC_CFUNC_P(ci->proc)) continue;
    const mrb_irep *irep = ci->proc->body.irep;
    if (!irep || !irep->debug_info || !ci->pc) continue;
    uint32_t idx = (uint32_t)(&ci->pc[-1] - irep->iseq);
    const char *f = mrb_debug_get_filename(mrb, irep, idx);
    int32_t l = mrb_debug_get_line(mrb, irep, idx);
    mrb_value e = mrb_ary_new_capa(mrb, 3);
    mrb_ary_push(mrb, e, f ? mrb_str_new_cstr(mrb, f) : mrb_nil_value());
    mrb_ary_push(mrb, e, mrb_fixnum_value(l));
    mrb_ary_push(mrb, e, ci->mid ? mrb_symbol_value(ci->mid) : mrb_nil_value());
    mrb_ary_push(mrb, ary, e);
  }
  return ary;
}

void
mrb_mruby_host_gem_init(mrb_state *mrb)
{
  struct RClass *h = mrb_define_module(mrb, "Host");
    mrb_define_module_function(mrb, h, "call", host_call, MRB_ARGS_REQ(2));
  mrb_define_module_function(mrb, h, "run", host_run, MRB_ARGS_REQ(3));
  mrb_define_module_function(mrb, h, "locs", host_locs, MRB_ARGS_NONE());
}

void
mrb_mruby_host_gem_final(mrb_state *mrb)
{
}
