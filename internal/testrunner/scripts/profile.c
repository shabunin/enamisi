/* Linked into C programs that CharmIDE profiles. The compiler calls the functions below around every
   function (-finstrument-functions); each thread keeps a tree of the calls it made. At exit the tree
   is written to the file named by $CHARM_PROFILE.

   Without further options a node's value is nanoseconds. With -DCHARM_HEAP it is bytes allocated and
   with -DCHARM_MUTEX nanoseconds spent waiting for mutexes. */
#define _GNU_SOURCE
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <time.h>
#include <unistd.h>

#define NI __attribute__((no_instrument_function))

typedef struct node {
	struct node *parent, *kids, *next;
	void *fn;
	unsigned long long value, calls;
} node;

static __thread node *cur;
static __thread unsigned long long last;
static node *roots;
static pthread_mutex_t lock = PTHREAD_MUTEX_INITIALIZER;
static pid_t program;

#ifdef CHARM_HEAP
void *__real_malloc(size_t);
void *__real_calloc(size_t, size_t);
void *__real_realloc(void *, size_t);
#define CALLOC __real_calloc
#else
#define CALLOC calloc
#endif
#ifdef CHARM_MUTEX
int __real_pthread_mutex_lock(pthread_mutex_t *);
#define LOCK __real_pthread_mutex_lock
#else
#define LOCK pthread_mutex_lock
#endif

NI static unsigned long long now(void)
{
	struct timespec t;
	clock_gettime(CLOCK_MONOTONIC, &t);
	return t.tv_sec * 1000000000ULL + t.tv_nsec;
}

NI static void start(void)
{
	cur = CALLOC(1, sizeof *cur);
	if (!cur)
		abort();
	LOCK(&lock);
	cur->next = roots;
	roots = cur;
	pthread_mutex_unlock(&lock);
	last = now();
}

#if !defined CHARM_HEAP && !defined CHARM_MUTEX
#define LAP() (cur->value += now() - last)
#define RESUME() (last = now())
#else
#define LAP() ((void)0)
#define RESUME() ((void)0)
#endif

NI void __cyg_profile_func_enter(void *fn, void *site)
{
	node *k;
	(void)site;
	if (!cur)
		start();
	LAP();
	for (k = cur->kids; k && k->fn != fn; k = k->next)
		;
	if (!k) {
		k = CALLOC(1, sizeof *k);
		if (!k)
			abort();
		k->fn = fn;
		k->parent = cur;
		k->next = cur->kids;
		cur->kids = k;
	}
	k->calls++;
	cur = k;
	RESUME();
}

NI void __cyg_profile_func_exit(void *fn, void *site)
{
	node *n;
	(void)site;
	if (!cur)
		return;
	LAP();
	for (n = cur; n->parent && n->fn != fn; n = n->parent) /* longjmp skips exits */
		;
	if (n->parent)
		cur = n->parent;
	RESUME();
}

#ifdef CHARM_HEAP
NI static void allocated(size_t n)
{
	if (!cur)
		start();
	cur->value += n;
}
NI void *__wrap_malloc(size_t n)
{
	allocated(n);
	return __real_malloc(n);
}
NI void *__wrap_calloc(size_t n, size_t size)
{
	allocated(n * size);
	return __real_calloc(n, size);
}
NI void *__wrap_realloc(void *p, size_t n)
{
	allocated(n);
	return __real_realloc(p, n);
}
#endif

#ifdef CHARM_MUTEX
NI int __wrap_pthread_mutex_lock(pthread_mutex_t *m)
{
	unsigned long long t;
	int r = pthread_mutex_trylock(m);
	if (r == 0)
		return r;
	if (!cur)
		start();
	t = now();
	r = __real_pthread_mutex_lock(m);
	cur->value += now() - t;
	return r;
}
#endif

NI static void dump(FILE *f, node *n, int parent, int *count)
{
	node *k;
	int me = (*count)++;
	fprintf(f, "%d %lx %llu %llu\n", parent, (unsigned long)n->fn, n->value, n->calls);
	for (k = n->kids; k; k = k->next)
		dump(f, k, me, count);
}

NI __attribute__((constructor)) static void begin(void)
{
	program = getpid();
}

/* Not static: its address in the file and in memory tell where the program was loaded. */
NI __attribute__((destructor)) void charm_profile_end(void)
{
	const char *path = getenv("CHARM_PROFILE");
	FILE *f;
	node *n;
	int count = 0;
	if (getpid() != program || !path)
		return;
	if (cur)
		LAP();
	f = fopen(path, "w");
	if (!f)
		return;
	fprintf(f, "%lx\n", (unsigned long)&charm_profile_end);
	for (n = roots; n; n = n->next)
		dump(f, n, -1, &count);
	fclose(f);
}
