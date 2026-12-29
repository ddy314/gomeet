// Each hop has its own work-group for all three layers. Consecutive lanes compute
// consecutive neurons, so each step reads a contiguous strip of weights.
inline float linear(__global const float *matrix, __local const float *x,
                    int inputs, int outputs, int lane) {
    float sum = matrix[inputs * outputs + lane];
    #pragma unroll 8
    for (int i = 0; i < inputs; i++)
        sum = fma(x[i], matrix[i * outputs + lane], sum);
    return sum;
}

__kernel void voice(__global const float *model,
                    __global const float *input,
                    __global float *output) {
    __global const float *second = model + (256 + 1) * 192;
    __global const float *third = second + (192 + 1) * 128;
    __local float x[256], h1[192], h2[128];
    int hop = get_group_id(0);
    int lane = get_local_id(0);
    input += hop * 256;
    output += hop * 64;

    x[lane] = input[lane];
    if (lane < 64)
        x[192 + lane] = input[192 + lane];
    barrier(CLK_LOCAL_MEM_FENCE);

    h1[lane] = fmax(0.0f, linear(model, x, 256, 192, lane));
    barrier(CLK_LOCAL_MEM_FENCE);

    if (lane < 128)
        h2[lane] = fmax(0.0f, linear(second, h1, 192, 128, lane));
    barrier(CLK_LOCAL_MEM_FENCE);

    if (lane < 64) {
        float logit = linear(third, h2, 128, 64, lane);
        output[lane] = 1.0f / (1.0f + exp(-logit));
    }
}
