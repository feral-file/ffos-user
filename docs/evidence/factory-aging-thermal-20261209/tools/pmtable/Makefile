obj-m := pmread.o
all:
	$(MAKE) -C /usr/lib/modules/$(shell uname -r)/build M=$(PWD) modules
