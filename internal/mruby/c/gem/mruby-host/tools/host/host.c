/*
** The program: starts mruby and runs what the host hands over, one unit at a
** time, each as a file name and a source. The
** host answers "unit" with "file NUL source", or with nothing at the end.
*/
#include <mruby.h>
#include <mruby/string.h>
#include <mruby/compile.h>
#include <mruby/variable.h>
#include <mruby/error.h>
#include <mruby/array.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

extern int32_t host_call_c(const char *op, size_t oplen, const char *in, size_t inlen,
                               char *out, size_t outcap);

static char *
fetch_unit(size_t *len)
{
  size_t cap = 4096;
  char *buf = malloc(cap);
  int32_t n = host_call_c("unit", 4, "", 0, buf, cap);
  if (n <= 0) { free(buf); return NULL; }
  if ((size_t)n > cap) {
    free(buf);
    cap = (size_t)n;
    buf = malloc(cap);
    host_call_c("", 0, "", 0, buf, cap);
  }
  *len = (size_t)n;
  return buf;
}

static void
fatal(mrb_state *mrb, const char *what)
{
  mrb_value exc = mrb_obj_value(mrb->exc);
  mrb->exc = NULL;
  mrb_value msg = mrb_obj_as_string(mrb, exc);
  mrb_value cls = mrb_obj_as_string(mrb, mrb_obj_value(mrb_obj_class(mrb, exc)));
  mrb_value out = mrb_str_new_cstr(mrb, what);
  mrb_str_cat_cstr(mrb, out, ": ");
  mrb_str_cat_str(mrb, out, msg);
  mrb_str_cat_cstr(mrb, out, " (");
  mrb_str_cat_str(mrb, out, cls);
  mrb_str_cat_cstr(mrb, out, ")");
  mrb_value bt = mrb_funcall(mrb, exc, "backtrace", 0);
  if (mrb_array_p(bt)) {
    mrb_int n = RARRAY_LEN(bt);
    for (mrb_int i = 0; i < n && i < 12; i++) {
      mrb_str_cat_cstr(mrb, out, "\n\tfrom ");
      mrb_str_cat_str(mrb, out, mrb_obj_as_string(mrb, mrb_ary_ref(mrb, bt, i)));
    }
  }
  host_call_c("fatal", 5, RSTRING_PTR(out), (size_t)RSTRING_LEN(out), NULL, 0);
}

int
main(int argc, char **argv)
{
  mrb_state *mrb = mrb_open();
  if (MRB_OPEN_FAILURE(mrb)) {
    host_call_c("fatal", 5, "mruby did not start", 19, NULL, 0);
    return 1;
  }
  mrb_value av = mrb_ary_new_capa(mrb, argc);
  for (int i = 1; i < argc; i++) mrb_ary_push(mrb, av, mrb_str_new_cstr(mrb, argv[i]));
  mrb_define_global_const(mrb, "ARGV", av);
  mrb_gv_set(mrb, mrb_intern_lit(mrb, "$0"), mrb_str_new_cstr(mrb, argc > 0 ? argv[0] : "mruby"));
  for (;;) {
    size_t len;
    char *u = fetch_unit(&len);
    if (u == NULL) break;
    const char *file = u;
    size_t flen = strlen(file);
    const char *src = u + flen + 1;
    size_t slen = len - flen - 1;
    mrb_ccontext *c = mrb_ccontext_new(mrb);
    mrb_ccontext_filename(mrb, c, file);
    mrb_load_nstring_cxt(mrb, src, slen, c);
    mrb_ccontext_free(mrb, c);
    free(u);
    if (mrb->exc) {
      fatal(mrb, "unit failed");
      mrb_close(mrb);
      return 1;
    }
  }
  mrb_close(mrb);
  return 0;
}
