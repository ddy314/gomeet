// Each work-group owns one 10 ms hop. Weights are transposed at load time
// so adjacent lanes read contiguous coefficients for consecutive neurons.
inline float linear(__global const float *matrix, __local const float *x,
                    int inputs, int outputs, int neuron) {
    float sum = matrix[inputs * outputs + neuron];
    #pragma unroll 8
    for (int i = 0; i < inputs; i++)
        sum = fma(x[i], matrix[i * outputs + neuron], sum);
    return sum;
}

inline void hidden(__global const float *matrix, __local const float *x,
                   __local float *y, int inputs, int outputs) {
    // A work-group may be narrower than a layer on some GPUs.
    for (int k = get_local_id(0); k < outputs; k += get_local_size(0))
        y[k] = fmax(0.0f, linear(matrix, x, inputs, outputs, k));
    barrier(CLK_LOCAL_MEM_FENCE);
}

inline void mask(__global const float *matrix, __local const float *x,
                 __global float *y, int inputs) {
    for (int k = get_local_id(0); k < 64; k += get_local_size(0)) {
        float logit = linear(matrix, x, inputs, 64, k);
        y[k] = 1.0f / (1.0f + exp(-logit));
    }
}

__kernel void voice(__global const float *model,
                    __global const float *input,
                    __global float *output, ulong personal) {
    __global const float *second = model + (384 + 1) * 768;
    __global const float *generic_head = second + (768 + 1) * 768;
    __global const float *fourth = generic_head + (768 + 1) * 64;
    __global const float *fifth = fourth + (1024 + 1) * 768;
    __global const float *sixth = fifth + (768 + 1) * 512;
    __local float a[1024], b[768];
    int hop = get_group_id(0);
    int lane = get_local_id(0);
    int stride = get_local_size(0);
    input += hop * 640;
    output += hop * 128;

    for (int i = lane; i < 384; i += stride)
        a[i] = input[i];
    if (personal)
        for (int i = lane; i < 256; i += stride)
            a[768 + i] = input[384 + i];
    barrier(CLK_LOCAL_MEM_FENCE);

    hidden(model, a, b, 384, 768);
    hidden(second, b, a, 768, 768);
    mask(generic_head, a, output, 768);
    if (!personal) {
        for (int i = lane; i < 64; i += stride)
            output[64 + i] = 0.0f;
        return;
    }

    // The shared activation now occupies a[0:768], next to the original
    // conditioning features at a[768:1024]. Both heads read the same trunk.
    hidden(fourth, a, b, 1024, 768);
    hidden(fifth, b, a, 768, 512);
    mask(sixth, a, output + 64, 512);
}
